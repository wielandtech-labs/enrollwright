// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/memory"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/devdata"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// yearDistricts are the four that every full run of TestSchoolYear has.
var yearDistricts = []yearDistrict{
	{name: "grade-ad-google", targets: [2]config.Target{config.TargetAD, config.TargetGoogle}, format: devdata.FormatPowerSchool},
	{name: "grade-entra-google", targets: [2]config.Target{config.TargetEntra, config.TargetGoogle}, format: devdata.FormatMapped},
	{name: "cohort-ad-google", cohort: true, targets: [2]config.Target{config.TargetAD, config.TargetGoogle}, format: devdata.FormatMapped},
	{name: "cohort-entra-google", cohort: true, targets: [2]config.Target{config.TargetEntra, config.TargetGoogle}, format: devdata.FormatPowerSchool},
}

type yearDistrict struct {
	name    string
	cohort  bool
	targets [2]config.Target
	format  devdata.Format // the PowerSchool one has no graduation year
	// dropPercent is limits.max_import_drop_percent, or zero for the default.
	dropPercent int
	// partialFrom is when the days with partial exports start, or zero for a day
	// that the seed gives.
	partialFrom time.Time
}

const (
	staffUsername = "office"

	defaultYearStudents = 50
	defaultYearSeed     = 34
)

// TestSchoolYear runs the commands once a day for a school year, with a person who
// approves everything, and checks every account after each day. Exports are broken,
// directories fail and runs are cut off, on days that the seed gives.
//
// Without ENROLLWRIGHT_TEST_STUDENTS it has one small district, and it is left out
// on Windows, where the disk is too slow for a year of runs. See "make year".
func TestSchoolYear(t *testing.T) {
	students, given := yearNumber(t, "ENROLLWRIGHT_TEST_STUDENTS", defaultYearStudents)
	seed, _ := yearNumber(t, "ENROLLWRIGHT_TEST_SEED", defaultYearSeed)
	if !given && runtime.GOOS == "windows" {
		t.Skip("set ENROLLWRIGHT_TEST_STUDENTS to run a school year on Windows")
	}
	for i, d := range yearDistricts {
		if !given && i > 0 {
			break
		}
		t.Run(d.name, func(t *testing.T) {
			t.Parallel()
			t.Logf("%d students, seed %d", students, seed)
			if err := runYear(t, d, int(students), seed); err != nil {
				t.Fatalf("%v\n\nTo run it again:\nENROLLWRIGHT_TEST_STUDENTS=%d ENROLLWRIGHT_TEST_SEED=%d go test -count=1 -timeout 0 -run '^TestSchoolYear$/^%s$' ./cmd/enrollwright",
					err, students, seed, d.name)
			}
		})
	}
}

// The check of how many students left is what keeps a bad export from turning them
// off. With the limit at its highest, exports without a fifth of the students get
// through, so the year has to fail.
func TestSchoolYearNeedsTheImportLimit(t *testing.T) {
	d := yearDistricts[0]
	d.dropPercent = 25
	d.partialFrom = time.Date(2026, time.September, 14, 0, 0, 0, 0, time.UTC)
	err := runYear(t, d, defaultYearStudents, defaultYearSeed)
	failure, ok := errors.AsType[*yearFailure](err)
	if !ok || !strings.Contains(failure.problem, "were turned off") {
		t.Fatalf("got %v, want active students who were turned off", err)
	}
	if want := "2026-09-16"; failure.day.Format(time.DateOnly) != want {
		t.Errorf("it failed on %s, want %s, the third day without them", failure.day.Format(time.DateOnly), want)
	}
	for _, text := range []string{"seed 34", "2026-09-16", d.name} {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("the message doesn't say %q: %v", text, err)
		}
	}
}

func yearNumber(t *testing.T, name string, otherwise uint64) (_ uint64, given bool) {
	t.Helper()
	text := os.Getenv(name)
	if text == "" {
		return otherwise, false
	}
	n, err := strconv.ParseUint(text, 10, 63)
	if err != nil {
		t.Fatalf("%s is %q, want a number", name, text)
	}
	return n, true
}

// yearFailure is the first thing that went wrong in a year.
type yearFailure struct {
	district string
	students int
	seed     uint64
	day      time.Time
	problem  string
	happened []string // what was done to the district that day
}

func (f *yearFailure) Error() string {
	text := fmt.Sprintf("%s with %d students, seed %d: the first bad day is %s: %s", f.district, f.students, f.seed, f.day.Format(time.DateOnly), f.problem)
	if len(f.happened) > 0 {
		text += "\nInjected that day: " + strings.Join(f.happened, "; ")
	}
	return text
}

// runYear returns a *yearFailure for the first day on which something is wrong.
func runYear(t *testing.T, d yearDistrict, students int, seed uint64) (err error) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		y := newYear(t, d, students, seed)
		err = y.run(students, seed)
		if failure, ok := errors.AsType[*yearFailure](err); ok {
			failure.district, failure.students, failure.seed, failure.happened = d.name, students, seed, y.happened
		}
	})
	return err
}

// year is a district, the person who runs Enrollwright there, and what goes wrong.
type year struct {
	*testing.T
	yearDistrict
	settings, db, secrets, export string

	dirs     [2]*flakyDirectory
	trouble  *trouble
	expected *expectedAccounts
	isSetUp  bool
	happened []string
	today    time.Time
}

func newYear(t *testing.T, d yearDistrict, students int, seed uint64) *year {
	t.Helper()
	folder := t.TempDir()
	y := &year{
		T: t, yearDistrict: d, settings: filepath.Join(folder, "e.yaml"), db: filepath.Join(folder, "e.db"),
		secrets: filepath.Join(folder, "secrets"), export: filepath.Join(folder, "in", "students.csv"),
		trouble: planTrouble(seed, d, students), expected: newExpectedAccounts(d),
	}
	groups := []string{"staff"}
	for _, school := range []string{"100", "110", "200", "210", "300", "310"} {
		groups = append(groups, "students-"+school)
	}
	files := ""
	for i, target := range d.targets {
		y.dirs[i] = &flakyDirectory{Directory: memory.New(target, []string{spellOU(target, "Students")}, groups)}
		// An account that no run may touch.
		y.dirs[i].Add(core.Account{TargetID: "staff", Username: staffUsername, Enabled: true, Placement: spellOU(target, "Staff"), Version: "0"})
		path := filepath.Join(folder, string(target)+".csv") // there is no such file
		memoryFiles.Store(path, y.dirs[i])
		t.Cleanup(func() { memoryFiles.Delete(path) })
		files += fmt.Sprintf("  %s: '%s'\n", target, path)
	}

	columns := "  preset: powerschool\n"
	if d.format == devdata.FormatMapped {
		columns = "  columns:\n"
		for _, name := range []string{
			"student_number", "status", "first_name", "middle_name", "last_name", "preferred_first_name", "grade", "school_code",
			"grad_year", "exit_date", "exit_reason",
		} {
			columns += "    " + name + ": " + name + "\n"
		}
	}
	placement := "{mode: grade, ou: '/Students/{{ .School }}/Grade {{ .Grade }}', managed_ous: ['/Students']}"
	if d.cohort {
		placement = "{mode: cohort, ou: '/Students/Class of {{ .GradYear }}', managed_ous: ['/Students']}"
	}
	limits := ""
	if d.dropPercent != 0 {
		limits = fmt.Sprintf("limits: {max_import_drop_percent: %d}\n", d.dropPercent)
	}
	write(t, y.settings, `district: {timezone: America/Detroit}
source:
  type: mapped-csv
  path: '`+filepath.Dir(y.export)+`'
  file: 'students*.csv'
  after_import: delete
`+columns+`targets: [`+string(d.targets[0])+`, `+string(d.targets[1])+`]
file_targets:
`+files+`username:
  templates:
    - '{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Last | slug | max 10 }}'
    - '{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Middle | initial }}{{ .Last | slug | max 10 }}'
email: '{{ .Username }}@students.example.org'
placement: `+placement+`
groups: [{name: 'students-{{ .School }}'}]
lifecycle: {holding_ou: '/Students/Disabled'}
`+limits)
	return y
}

// fail ends the year.
func (y *year) fail(format string, args ...any) error {
	return &yearFailure{day: y.today, problem: fmt.Sprintf(format, args...)}
}

func (y *year) run(size int, seed uint64) error {
	days, err := devdata.Timeline(size, seed)
	if err != nil {
		return err
	}
	for day, students := range days {
		y.today, y.happened = day, nil
		// In the morning, in the district's time zone.
		time.Sleep(time.Until(day.Add(10 * time.Hour)))
		if err := y.spendDay(students); err != nil {
			return err
		}
	}
	if left := y.trouble.left(); len(left) > 0 {
		return y.fail("the year is over, but these never happened: %s", strings.Join(left, "; "))
	}
	if y.expected.waits(y.today) {
		return y.fail("the year is over, but not the rollover")
	}
	return nil
}

// spendDay writes the export, does what a person does each morning, and checks the
// accounts.
func (y *year) spendDay(students []core.Student) error {
	badExport, err := y.writeExport(students)
	if err != nil {
		return err
	}
	fault, ok := y.trouble.connectorFault(y.today)
	if ok {
		y.dirs[fault.directory].next = fault.kind
		y.dirs[fault.directory].in = fault.in
	}
	writes := y.writes()

	done, workErr := y.work()
	if ok && !slices.Contains(y.dirs[fault.directory].happened, fault.kind) {
		y.trouble.postpone(fault) // there was too little to do today
	}
	excused := badExport // from finishing the run today
	for _, dir := range y.dirs {
		excused = excused || dir.down
		for _, kind := range dir.happened {
			y.happened = append(y.happened, fmt.Sprintf("%s (%s)", kind, dir.Name()))
		}
		dir.next, dir.down, dir.happened = faultNone, false, nil
	}
	if workErr != nil {
		return workErr
	}
	if !done && !excused {
		return y.fail("the run was not finished, although nothing kept it from that")
	}
	if badExport && !done && y.writes() != writes {
		return y.fail("accounts changed after a rejected export")
	}

	accounts, err := y.accounts()
	if err != nil {
		return err
	}
	// After a bad export, the accounts may be as they were the day before.
	upToDate := done && !badExport
	if problem := y.expected.check(y.today, students, accounts, upToDate); problem != "" {
		return y.fail("%s", problem)
	}
	return nil
}

func (y *year) writes() int { return y.dirs[0].made + y.dirs[1].made }

// writeExport reports whether the export is a bad one.
func (y *year) writeExport(students []core.Student) (bad bool, err error) {
	fault := y.trouble.exports[y.today]
	partial := y.trouble.partial(y.today)
	switch {
	case partial >= 0:
		y.happened = append(y.happened, "an export without a fifth of the students")
		students = withoutAFifth(students, partial)
	case fault != devdata.FaultNone:
		y.happened = append(y.happened, "an export with the fault "+string(fault))
	}
	files, err := devdata.Export(students, y.format, fault)
	if err != nil {
		return false, err
	}
	write(y.T, y.export, string(files[0].Data))
	return partial >= 0 || fault != devdata.FaultNone, nil
}

// withoutAFifth leaves out the same active students each day, and one more who is
// another one each day, because the same file never counts twice.
func withoutAFifth(students []core.Student, day int) []core.Student {
	var kept []core.Student
	active := 0
	for _, s := range students {
		if s.Status == core.StatusActive {
			active++
			if active%5 == 0 || active == 5*day+1 {
				continue
			}
		}
		kept = append(kept, s)
	}
	return kept
}

// work is a person's morning: the daily run, and the rollover once the SIS is ready.
// It reports whether everything there was to do is done.
func (y *year) work() (done bool, err error) {
	// While a rollover is started, no other plan can be made.
	if code, _ := y.command(rolloverCommand, "status"); code == 11 {
		return y.rollOver()
	}
	if done, err := y.dailyRun(); !done || err != nil {
		return false, err
	}
	if code, _ := y.command(rolloverCommand, "status"); code == 11 {
		return y.rollOver()
	}
	return true, nil
}

func (y *year) dailyRun() (done bool, err error) {
	if !y.isSetUp {
		if err := y.setUp(); err != nil {
			return false, err
		}
	}
	code, out := y.command(planCommand, "create")
	if code == 2 && strings.Contains(out, "add --school-year") {
		// Issue #101 is to make this unnecessary. The person knows whether the SIS has
		// moved up.
		end := "2027"
		if !y.today.Before(time.Date(2027, time.July, 8, 0, 0, 0, 0, time.UTC)) {
			end = "2028"
		}
		code, out = y.command(planCommand, "create", "--school-year", end)
	}
	switch code {
	case 0:
		return true, nil
	case 10:
	case 11:
		if code, out := y.command(planCommand, "approve", y.lastPlan(), "--reason", "simulated"); code != 0 {
			return false, y.fail("plan approve: exit code %d\n%s", code, out)
		}
	default:
		return false, y.unlessInjected("plan create", code, out)
	}
	return y.apply(applyCommand, y.lastPlan())
}

// setUp does what a person does before the first plan.
func (y *year) setUp() error {
	// An import takes no secrets.
	importOnly := func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
		i := slices.Index(args, "--secrets")
		return importCommand(ctx, slices.Delete(args, i, i+2)[1:], stdout, stderr)
	}
	export := readFile(y.T, y.export)
	if code, out := y.command(importOnly, "import", "--create-db"); code != 0 {
		return y.fail("import: exit code %d\n%s", code, out)
	}
	write(y.T, y.export, export) // the import deleted it
	if code, out := y.command(adoptCommand, "scan", "--out", filepath.Join(filepath.Dir(y.settings), "accounts.csv")); code != 0 {
		return y.fail("adopt scan: exit code %d\n%s", code, out)
	}
	for _, target := range y.targets {
		if code, out := y.command(targetCommand, "enable", string(target)); code != 0 {
			return y.fail("target enable: exit code %d\n%s", code, out)
		}
	}
	y.isSetUp = true
	return nil
}

func (y *year) rollOver() (done bool, err error) {
	if !y.trouble.rolloverFailed {
		y.dirs[1].next, y.dirs[1].in = faultOutage, 1
	}
	if code, out := y.command(rolloverCommand, "preview"); code != 11 {
		return false, y.unlessInjected("rollover preview", code, out)
	}
	id := y.lastPlan()
	if code, out := y.command(rolloverCommand, "approve", id, "--reason", "simulated"); code != 0 {
		return false, y.fail("rollover approve: exit code %d\n%s", code, out)
	}
	done, err = y.apply(rolloverCommand, "apply", id)
	y.trouble.rolloverFailed = y.trouble.rolloverFailed || slices.Contains(y.dirs[1].happened, faultOutage)
	if done {
		y.expected.rolledOver = true
	}
	return done, err
}

// apply carries out a plan. If the run is cut off or something fails, it goes on,
// but not for longer than a person would try.
func (y *year) apply(run yearCommand, args ...string) (done bool, err error) {
	for range 3 {
		code, out := y.command(run, args...)
		if code == 0 {
			return true, nil
		}
		if err := y.unlessInjected(args[0], code, out); err != nil {
			return false, err
		}
	}
	return false, nil
}

// unlessInjected returns an error, with what the command printed, if it failed
// although nothing was done to make it fail.
func (y *year) unlessInjected(name string, code int, out string) error {
	if len(y.happened)+len(y.dirs[0].happened)+len(y.dirs[1].happened) > 0 {
		return nil
	}
	return y.fail("%s: exit code %d\n%s", name, code, out)
}

// command runs one command to its end, or until something cuts it off. It returns
// the exit code and everything that was printed.
func (y *year) command(run yearCommand, args ...string) (code int, out string) {
	ctx, stop := context.WithCancel(y.Context())
	defer stop()
	for _, dir := range y.dirs {
		dir.stop = stop
	}
	var text bytes.Buffer
	defer func() {
		if r := recover(); r != nil {
			if r != errCrash {
				panic(r)
			}
			code, out = -1, "the program crashed"
		}
	}()
	if args[0] != "status" {
		args = append(args, "--secrets", y.secrets)
	}
	code = run(ctx, append(args, "--config", y.settings, "--db", y.db), &text, &text)
	return code, text.String()
}

type yearCommand func(ctx context.Context, args []string, stdout, stderr io.Writer) int

func (y *year) lastPlan() string {
	y.Helper()
	view, err := store.OpenReadOnly(y.Context(), y.db)
	if err != nil {
		y.Fatal(err)
	}
	defer func() { _ = view.Close() }()
	plans, err := view.Plans(y.Context())
	if err != nil || len(plans) == 0 {
		y.Fatalf("%d plans, %v", len(plans), err)
	}
	return strconv.FormatInt(plans[0].ID, 10)
}

// accounts reads both directories, also while they are down.
func (y *year) accounts() (accounts [2][]core.Account, err error) {
	for i, dir := range y.dirs {
		if accounts[i], err = dir.Directory.List(y.Context()); err != nil {
			return accounts, err
		}
	}
	return accounts, nil
}
