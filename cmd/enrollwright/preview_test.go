// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/devdata"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const sampleData = "../../testdata"

// district runs previews of the sample district with the example settings.
type district struct {
	t                    *testing.T
	folder, settings, db string
	export, directory    string
	stdout, stderr       string
	schoolYear           string
	unscanned            bool // no scan for existing accounts has finished
}

// scanned acts as if a scan had finished before the first plan.
func (d *district) scanned(args []string) {
	d.t.Helper()
	if d.unscanned || !slices.Contains(args, "--create-db") {
		return
	}
	db, err := store.Open(d.t.Context(), d.db)
	if err != nil {
		d.t.Fatal(err)
	}
	err = db.SaveAdoptScan(d.t.Context(), func(int64) (store.AdoptScan, error) {
		return store.AdoptScan{Person: "tester", FinishedAt: time.Now(), Targets: map[string]string{
			"active_directory (file)": "active_directory", "google (file)": "google",
		}}, nil
	})
	if err := errors.Join(err, db.Close()); err != nil {
		d.t.Fatal(err)
	}
}

// newDistrict uses the settings of docs/quickstart.yaml, which are those in
// docs/SPEC.md. The directory is one of the files in testdata.
func newDistrict(t *testing.T, directory string) *district {
	t.Helper()
	folder := t.TempDir()
	d := &district{
		t: t, folder: folder, settings: filepath.Join(folder, "e.yaml"), db: filepath.Join(folder, "e.db"),
		export: filepath.Join(folder, "in", "students.csv"), directory: filepath.Join(folder, "google.csv"), schoolYear: "2027",
	}
	text := readFile(t, "../../docs/quickstart.yaml")
	for _, name := range []string{"in", "archive", "google.csv"} {
		if !strings.Contains(text, ": demo/"+name) {
			t.Fatalf("docs/quickstart.yaml doesn't name demo/%s", name)
		}
		text = strings.ReplaceAll(text, ": demo/"+name, ": '"+filepath.Join(folder, name)+"'")
	}
	write(t, d.settings, text)
	write(t, d.export, "")
	if err := os.Remove(d.export); err != nil {
		t.Fatal(err)
	}
	write(t, d.directory, readFile(t, filepath.Join(sampleData, "directory", directory)))
	return d
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func (d *district) receive(name string) {
	d.t.Helper()
	write(d.t, d.export, readFile(d.t, filepath.Join(sampleData, "powerschool", name)))
}

// preview checks the exit code, and that the directory stays as it was.
func (d *district) preview(wantCode int, args ...string) {
	d.t.Helper()
	d.scanned(args)
	before := readFile(d.t, d.directory)
	var stdout, stderr bytes.Buffer
	args = append([]string{"--config", d.settings, "--db", d.db, "--school-year", d.schoolYear}, args...)
	code := previewCommand(d.t.Context(), args, &stdout, &stderr)
	d.stdout, d.stderr = stdout.String(), stderr.String()
	if code != wantCode {
		d.t.Fatalf("exit code %d, want %d\n%s%s", code, wantCode, d.stdout, d.stderr)
	}
	if readFile(d.t, d.directory) != before {
		d.t.Fatal("a preview changed the directory")
	}
	if _, err := os.Stat(d.directory + ".lock"); !os.IsNotExist(err) {
		d.t.Fatalf("a preview locked the directory for writing (%v)", err)
	}
}

func (d *district) wantOutput(texts ...string) {
	d.t.Helper()
	for _, text := range texts {
		if !strings.Contains(d.stdout, text) {
			d.t.Errorf("the output doesn't say %q:\n%s", text, d.stdout)
		}
	}
}

// latest returns the preview of the last import, for its steps.
func (d *district) latest() *preview.Preview {
	d.t.Helper()
	year := map[string]int{"2027": 2027, "2028": 2028}[d.schoolYear]
	var out bytes.Buffer
	made, err := makePreview(d.t.Context(), previewOptions{settings: d.settings, database: d.db, schoolYear: year}, &out, &out)
	if err != nil {
		d.t.Fatal(err)
	}
	return made
}

// apply does what a later version will do after a preview.
func (d *district) apply(p *preview.Preview) {
	d.t.Helper()
	db, err := store.OpenExisting(d.t.Context(), d.db)
	if err != nil {
		d.t.Fatal(err)
	}
	var names []store.Reservation
	for _, u := range p.Usernames {
		names = append(names, store.Reservation{StudentNumber: u.StudentNumber, Username: u.Username.Username, First: u.First, Last: u.Last, ReservedAt: time.Now()})
	}
	if err := db.ReserveUsernames(d.t.Context(), names); err != nil {
		d.t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		d.t.Fatal(err)
	}
	dir, err := file.Open("google", d.directory)
	if err != nil {
		d.t.Fatal(err)
	}
	results := map[string]core.Result{}
	for _, step := range p.Checked.Steps() {
		c := step.Change
		if last, ok := results[c.StudentNumber]; ok {
			c.TargetID, c.BaseVersion = last.TargetID, last.Version
		}
		if c.Kind == core.ChangeCreate {
			c.Password = core.NewSecret("first-" + c.StudentNumber)
		}
		if results[c.StudentNumber], err = dir.Apply(d.t.Context(), c); err != nil {
			d.t.Fatalf("%s for %s: %v", c.Kind, c.StudentNumber, err)
		}
	}
	if err := dir.Close(); err != nil {
		d.t.Fatal(err)
	}
	if err := os.Remove(d.directory + ".lock"); err != nil {
		d.t.Fatal(err)
	}
}

// who returns the students with a kind of change, once each.
func who(p *preview.Preview, kind core.ChangeKind) []string {
	var numbers []string
	for _, step := range p.Checked.Steps() {
		if step.Change.Kind == kind {
			numbers = append(numbers, step.Change.StudentNumber)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(numbers)))
}

func wantStudents(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: got %q, want %q", what, got, want)
	}
}

// sleepUntil moves the clock of a synctest bubble, which starts in 2000.
func sleepUntil(year int, month time.Month, day int) {
	time.Sleep(time.Until(time.Date(year, month, day, 17, 0, 0, 0, time.UTC)))
}

// The three good exports, one after the other, as testdata/README.md describes.
func TestPreviewSampleDistrict(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "empty.csv")

		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")
		d.preview(10, "--create-db")
		d.wantOutput("Imported students.csv: 12 students, 10 active.")
		p := d.latest()
		wantStudents(t, "spring creates", who(p, core.ChangeCreate),
			"001001", "001002", "001003", "001004", "001005", "001006", "001007", "001008", "001010", "001012")
		usernames := map[string]string{}
		for _, u := range p.Usernames {
			usernames[u.StudentNumber] = u.Username.Username
		}
		for number, want := range map[string]string{"001001": "30asmith", "001002": "30ajsmith", "001003": "31jobriennune"} {
			if usernames[number] != want {
				t.Errorf("the username of %s is %q, want %q", number, usernames[number], want)
			}
		}
		d.apply(p)
		d.preview(0)
		d.wantOutput("There is no new export", "from March 1, 2027 at 12:00, with 12 students, 10 active", "There is nothing to change.")

		sleepUntil(2027, time.April, 12)
		d.receive("02-transfers.csv")
		d.preview(10)
		p = d.latest()
		wantStudents(t, "transfer creates", who(p, core.ChangeCreate), "001009")
		wantStudents(t, "transfer disables", who(p, core.ChangeDisable), "001012")
		// Riley is created and put in a group. The other account is disabled, taken out
		// of its group and moved.
		if steps := len(p.Checked.Steps()); steps != 5 {
			t.Errorf("%d changes after the transfers, want 5", steps)
		}
		d.apply(p)

		sleepUntil(2027, time.July, 9)
		d.schoolYear = "2028"
		d.finishRollover(2027)
		d.receive("03-after-rollover.csv")
		d.preview(10, "--details")
		d.wantOutput("due to be disabled later: 2", "001006   due 2027-08-03  The student graduated.", "001007   due 2027-08-03  The student graduated.")
		p = d.latest()
		wantStudents(t, "rollover creates", who(p, core.ChangeCreate), "001011", "001013")
		wantStudents(t, "rollover disables", who(p, core.ChangeDisable))
		wantStudents(t, "rollover moves", who(p, core.ChangeMove), "001001", "001002", "001003", "001004", "001005", "001008", "001009")
		for _, u := range p.Usernames {
			if u.StudentNumber == "001013" && u.Username.Username != "30asmith2" {
				t.Errorf("the third Alex Smith gets %q", u.Username.Username)
			}
		}
		d.apply(p)
		d.preview(0)

		sleepUntil(2027, time.August, 2)
		d.preview(0)
		sleepUntil(2027, time.August, 3)
		d.preview(10)
		wantStudents(t, "graduates", who(d.latest(), core.ChangeDisable), "001006", "001007")
	})
}

func TestPreviewExistingDirectory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "google.csv")
		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")
		d.preview(10, "--create-db", "--details")
		d.wantOutput("account_may_exist", "unlinked_accounts")
		p := d.latest()
		if created := who(p, core.ChangeCreate); len(created) != 8 || slices.Contains(created, "001012") || slices.Contains(created, "001003") {
			t.Errorf("creates for %q, but Ivy Dunn already has an account, and José may have one", created)
		}
		for _, step := range p.Checked.Steps() {
			if step.Change.TargetID != "" && step.Change.TargetID != "g-1" {
				t.Errorf("a change to %s, which is not a student's account", step.Change.TargetID)
			}
		}
		d.receive("02-transfers.csv")
		sleepUntil(2027, time.April, 12)
		d.preview(10)
		p = d.latest()
		wantStudents(t, "disables", who(p, core.ChangeDisable), "001012")
	})
}

func TestPreviewRejectedExports(t *testing.T) {
	for name, want := range map[string]string{
		"90-bad-most-students-missing.csv": "active students would go from 10 to 4",
		"91-bad-cut-off.csv":               "row 7",
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newDistrict(t, "empty.csv")
				sleepUntil(2027, time.March, 1)
				d.receive("01-spring.csv")
				d.preview(10, "--create-db")
				before := d.latest()

				d.receive(name)
				d.preview(2)
				if d.stdout != "" || !strings.Contains(d.stderr, want) {
					t.Errorf("stdout %q, stderr %q", d.stdout, d.stderr)
				}
				if _, err := os.Stat(d.export); err != nil {
					t.Errorf("the rejected export is gone: %v", err)
				}
				if err := os.Remove(d.export); err != nil {
					t.Fatal(err)
				}
				after := d.latest()
				if after.Import != before.Import || len(after.Checked.Steps()) != len(before.Checked.Steps()) {
					t.Error("the rejected export changed the preview")
				}
			})
		})
	}
}

func TestPreviewOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "google.csv")
		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")
		// Otherwise José waits for a person to look at the account.
		rows := strings.Split(readFile(t, d.directory), "\n")
		write(t, d.directory, strings.Join(slices.DeleteFunc(rows, func(row string) bool { return strings.Contains(row, "31jobriennune") }), "\n"))
		names := []string{"Alex", "Smith", "Dunn", "asmith", "@students", "José", "Núñez", "obrien"}
		check := func(what, text string, wantNames bool) {
			t.Helper()
			for _, name := range names {
				if strings.Contains(text, name) != wantNames {
					t.Errorf("%s: has %q: %t, want %t", what, name, !wantNames, wantNames)
				}
			}
		}
		jsonFile, csvFile := filepath.Join(d.folder, "p.json"), filepath.Join(d.folder, "p.csv")
		d.preview(10, "--create-db", "--details", "--format", "json", "--out", jsonFile)
		check("text", d.stdout+d.stderr, false)
		check("json", readFile(t, jsonFile), false)
		d.wantOutput("001001", "/Students/300/Grade 9", "students-300", "Wrote "+jsonFile)
		var report preview.Report
		if err := json.Unmarshal([]byte(readFile(t, jsonFile)), &report); err != nil {
			t.Fatal(err)
		}
		if report.Status != preview.StatusReady || len(report.Changes) == 0 || len(report.Review) == 0 || report.Import.Active != 10 {
			t.Errorf("the JSON file says %+v", report)
		}
		d.preview(10, "--format", "csv", "--out", csvFile)
		check("csv", readFile(t, csvFile), false)
		lines, err := csv.NewReader(strings.NewReader(readFile(t, csvFile))).ReadAll()
		if err != nil || len(lines) != 1+len(report.Changes)+len(report.Review) {
			t.Errorf("the CSV file has %d rows (%v)", len(lines), err)
		}

		d.preview(2, "--format", "csv", "--out", csvFile)
		if !strings.Contains(d.stderr, "already exists") {
			t.Errorf("stderr %q", d.stderr)
		}
		if strings.Contains(d.stderr, "Privacy reminder") {
			t.Error("a reminder without names")
		}

		if err := os.Remove(csvFile); err != nil {
			t.Fatal(err)
		}
		d.preview(10, "--details", "--show-names", "--format", "csv", "--out", csvFile)
		check("text with names", d.stdout, true)
		check("csv with names", readFile(t, csvFile), true)
		if !strings.Contains(d.stderr, "Privacy reminder") {
			t.Error("no privacy reminder")
		}
	})
}

func TestPreviewErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "empty.csv")
		says := func(want string) {
			t.Helper()
			if !strings.Contains(d.stderr, want) {
				t.Errorf("stderr is %q, want %q", d.stderr, want)
			}
		}
		d.preview(1)
		says("add --create-db")
		d.preview(2, "--create-db") // nothing was ever imported
		says("no file named students*.csv")

		d.preview(2, "extra")
		says(previewUsage)
		d.preview(2, "--format", "xml", "--out", "x")
		says("--format must be json or csv")
		d.preview(2, "--format", "csv")
		says("used together")
		d.preview(2, "--out", "x")
		says("used together")
		d.preview(2, "--format", "csv", "--out", filepath.Join(d.folder, "missing", "x.csv"))
		says("the folder for --out does not exist")
		d.preview(2, "--school-year", "27")
		says("four-digit")

		// The export must still be there after every one of these.
		d.receive("01-spring.csv")
		good := readFile(t, d.settings)
		write(t, d.settings, "colour: blue")
		d.preview(2)
		says("unknown key")
		write(t, d.settings, strings.Replace(good, "targets: [google]", "targets: [google, active_directory]", 1))
		d.preview(2)
		says("the settings need an active_directory section")
		write(t, d.settings, strings.Replace(good, "targets: [google]", "targets: [google, active_directory]\nactive_directory: {domain: ad.example.test, user: e@ad.example.test}", 1))
		d.preview(1)
		says("connecting to Active Directory needs the password of its service account: secret not found")
		write(t, d.settings, strings.Replace(good, "targets: [google]", "targets: [google, entra]", 1))
		d.preview(2)
		says("a section with tenant, client_id and administrative_unit")
		write(t, d.settings, good)
		accounts := readFile(t, d.directory)
		write(t, d.directory, "not,a,directory\n")
		d.preview(1)
		write(t, d.directory, accounts)
		if _, err := os.Stat(d.export); err != nil {
			t.Fatalf("the export was used up: %v", err)
		}

		// In July, only a person knows which school year the export is for. This
		// district has no accounts yet, so many students wait.
		sleepUntil(2027, time.July, 9)
		var stdout, stderr bytes.Buffer
		code := previewCommand(t.Context(), []string{"--config", d.settings, "--db", d.db}, &stdout, &stderr)
		if code != 0 || !strings.Contains(stderr.String(), "students wait") || !strings.Contains(stdout.String(), "grad_year_unknown") {
			t.Errorf("code %d, stderr %q\n%s", code, stderr.String(), &stdout)
		}
		// By September the import is still from July, so nothing is certain.
		sleepUntil(2027, time.September, 9)
		stderr.Reset()
		if code := previewCommand(t.Context(), []string{"--config", d.settings, "--db", d.db}, &stdout, &stderr); code != 0 || !strings.Contains(stderr.String(), "students wait") {
			t.Errorf("code %d for an old import, stderr %q", code, &stderr)
		}
	})
}

func TestPreviewWarnings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "empty.csv")
		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")
		d.preview(10, "--create-db")
		if strings.Contains(d.stderr, "Warning") {
			t.Errorf("a warning about the right school year: %s", d.stderr)
		}
		d.schoolYear = "2028"
		d.preview(10)
		if !strings.Contains(d.stderr, "--school-year is 2028, but the last import is from the school year that ends in 2027") {
			t.Errorf("no warning about the wrong school year: %s", d.stderr)
		}
	})
}

// The students are saved even if the export can't be deleted, so the preview is
// still right.
func TestPreviewExportStays(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a folder that this user can't write to")
	}
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "empty.csv")
		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")
		in := filepath.Dir(d.export)
		if err := os.Chmod(in, 0o500); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(in, 0o700) }()
		d.preview(10, "--create-db")
		if !strings.Contains(d.stderr, "could not be deleted or archived") {
			t.Errorf("stderr %q", d.stderr)
		}
	})
}

// Preview code gets a file.Reader, and this makes sure that one can't write.
func TestReadersCannotWrite(t *testing.T) {
	d := newDistrict(t, "google.csv")
	settings, err := config.Load(d.settings)
	if err != nil {
		t.Fatal(err)
	}
	readers, err := openReaders(settings, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(readers) != 1 {
		t.Fatalf("%d readers", len(readers))
	}
	for target, reader := range readers {
		if _, writes := reader.(core.Connector); writes {
			t.Errorf("the reader for %s can write", target)
		}
	}
}

func TestPreviewNeedsApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "empty.csv")
		students, err := devdata.Students(200, 1)
		if err != nil {
			t.Fatal(err)
		}
		files, err := devdata.Export(students, devdata.FormatPowerSchool, devdata.FaultNone)
		if err != nil {
			t.Fatal(err)
		}
		write(t, d.export, string(files[0].Data))
		d.preview(11, "--create-db")
		d.wantOutput("Over a limit: google: ", "need a person's approval")
	})
}

// Each run is over 10,000 students: once with an empty directory, and once with
// an account for everyone that has to change.
func TestPreviewTenThousandStudents(t *testing.T) {
	const limit = 60 * time.Second
	timed := func(name string, prepare func(*district)) *preview.Preview {
		var made *preview.Preview
		start := time.Now() // outside the bubble, where time is real
		synctest.Test(t, func(t *testing.T) {
			d := newDistrict(t, "empty.csv")
			prepare(d)
			d.preview(11, "--create-db", "--details", "--format", "csv", "--out", filepath.Join(d.folder, "p.csv"))
			made = d.latest()
		})
		took := time.Since(start)
		t.Logf("%s: %d changes in %s, with a second preview", name, len(made.Checked.Steps()), took)
		if took > limit {
			t.Errorf("%s took %s", name, took)
		}
		return made
	}
	students, err := devdata.Students(10_000, 1)
	if err != nil {
		t.Fatal(err)
	}
	export := func(students []core.Student) string {
		files, err := devdata.Export(students, devdata.FormatPowerSchool, devdata.FaultNone)
		if err != nil {
			t.Fatal(err)
		}
		return string(files[0].Data)
	}
	empty := timed("empty directory", func(d *district) { write(t, d.export, export(students)) })

	accounts := map[string][]string{}
	for _, step := range empty.Checked.Steps() {
		if step.Change.Kind == core.ChangeCreate {
			after := step.Change.After
			number := step.Change.StudentNumber
			accounts[number] = []string{"id-" + number, number, after[core.KeyUsername], after[core.KeyEmail], "true", "/Students/Old", "students-old", "false", ""}
		}
	}
	for i := range students {
		if i%20 == 0 && students[i].Status == core.StatusActive {
			students[i].Status = core.StatusInactive
		}
	}
	full := timed("full directory", func(d *district) {
		write(t, d.export, export(students))
		var text strings.Builder
		text.WriteString(readFile(t, d.directory))
		for _, row := range accounts {
			text.WriteString(strings.Join(row, ",") + "\n")
		}
		write(t, d.directory, text.String())
	})
	count := func(kind core.ChangeKind) int {
		return len(slices.DeleteFunc(full.Checked.Steps(), func(s plan.Step) bool { return s.Change.Kind != kind }))
	}
	if count(core.ChangeMove) < 8000 || count(core.ChangeDisable) < 400 || count(core.ChangeCreate) != 0 {
		t.Errorf("%d moves, %d disables, %d creates", count(core.ChangeMove), count(core.ChangeDisable), count(core.ChangeCreate))
	}
}
