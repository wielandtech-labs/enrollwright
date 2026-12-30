// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const rulesUsage = `Usage: enrollwright rules test --config PATH --student-number N [--db PATH] [--school-year YEAR]

Shows what each template in the settings gives for one student from the last
import. Nothing is saved or changed, and passwords are never shown. The output
can contain the student's name.

Accounts are not read. A real run may choose another username if this one is
taken, and an existing account keeps its email. Special characters in the OU are
not escaped here.

  --config PATH        The settings file
  --student-number N   The student, with any zeros at the start
  --db PATH            The database (default "` + defaultDatabase + `" in the current folder)
  --school-year YEAR   The year in which the school year of the student's last
                       import ends, such as 2027. Needed only if the date of
                       that import does not show it
`

// errStudentUnknown means the database has no such student.
var errStudentUnknown = errors.New("unknown student")

// runRules returns 0 if the student gets a username and every other template
// works, 2 if not or if the student, settings or arguments are wrong, and 1 for
// any other failure.
func runRules(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "test" {
		_, _ = fmt.Fprint(stderr, rulesUsage)
		return 2
	}
	flags := flag.NewFlagSet("rules test", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, rulesUsage) }
	settingsPath := flags.String("config", "", "")
	number := flags.String("student-number", "", "")
	database := flags.String("db", defaultDatabase, "")
	schoolYear := flags.Int("school-year", 0, "")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if *settingsPath == "" || *number == "" || flags.NArg() > 0 {
		flags.Usage()
		return 2
	}
	if !schoolYearOK(flags, *schoolYear, stderr) {
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	report, complete, err := testRules(ctx, *settingsPath, *database, *number, *schoolYear)
	if err != nil {
		if errors.Is(err, rules.ErrSchoolYearUnknown) {
			err = fmt.Errorf("%w. To say which, add --school-year", err)
		}
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		_, invalid := errors.AsType[config.Problems](err)
		if invalid || errors.Is(err, errStudentUnknown) || errors.Is(err, rules.ErrSchoolYearUnknown) {
			return 2
		}
		return 1
	}
	if _, err := io.WriteString(stdout, report); err != nil {
		return 1
	}
	if !complete {
		return 2
	}
	return 0
}

// schoolYearOK checks --school-year, if it was given. It says what is wrong.
func schoolYearOK(flags *flag.FlagSet, year int, stderr io.Writer) bool {
	given := false
	flags.Visit(func(f *flag.Flag) { given = given || f.Name == "school-year" })
	if given && (year < 1000 || year > 9999) {
		_, _ = fmt.Fprintln(stderr, "enrollwright: --school-year must be a four-digit year, such as 2027")
		return false
	}
	return true
}

func testRules(ctx context.Context, settingsPath, database, number string, schoolYear int) (report string, complete bool, err error) {
	settings, err := config.Load(settingsPath)
	if err != nil {
		return "", false, err
	}
	db, err := store.OpenReadOnly(ctx, database)
	if err != nil {
		return "", false, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()

	latest, found, err := db.LatestImport(ctx)
	if err != nil {
		return "", false, err
	}
	if !found {
		return "", false, fmt.Errorf("%w: no students have been imported into this database yet", errStudentUnknown)
	}
	student, err := findStudent(ctx, db, number)
	if err != nil {
		return "", false, err
	}
	reservations, err := db.ReservedUsernames(ctx)
	if err != nil {
		return "", false, err
	}
	var saved []string
	for _, r := range reservations {
		if r.StudentNumber == number {
			saved = append(saved, r.Username)
		}
	}
	if schoolYear == 0 {
		// The grade is as old as the last import that had the student, so
		// today's date, or that of a later import, could give a wrong year.
		imp, err := db.Import(ctx, student.LastImportID)
		if err != nil {
			return "", false, err
		}
		status, err := rollover.Load(ctx, db, settings, time.Now())
		if err != nil {
			return "", false, err
		}
		if schoolYear, _ = rules.SchoolYearEnd(imp.ImportedAt, settings); imp.ID == latest.ID {
			schoolYear, _ = status.SchoolYearEnd(imp.ImportedAt)
		}
	}
	one := []store.SavedStudent{student}
	if _, err := preview.KeepGradYears(ctx, db, one, schoolYear, false); err != nil {
		return "", false, err
	}
	student = one[0]
	result, err := rules.RenderStudent(rules.StudentInput{
		Settings: settings, Student: student.Student, SchoolYearEnd: schoolYear, SavedUsernames: saved,
	})
	if err != nil {
		return "", false, err
	}
	// Another import can finish while this runs, so a student from a newer one
	// than latest is not missing.
	missing := student.LastImportID < latest.ID
	return formatRules(student.Student, missing, len(saved), result), result.Complete(), nil
}

func findStudent(ctx context.Context, db *store.View, number string) (store.SavedStudent, error) {
	students, err := db.Students(ctx)
	if err != nil {
		return store.SavedStudent{}, err
	}
	for _, s := range students {
		if s.StudentNumber == number {
			return s, nil
		}
	}
	return store.SavedStudent{}, fmt.Errorf("%w: no imported student has the number %q. Include any zeros at the start",
		errStudentUnknown, number)
}

func formatRules(s core.Student, missing bool, saved int, result rules.StudentResult) string {
	var b strings.Builder
	line := func(format string, args ...any) { _, _ = fmt.Fprintf(&b, format+"\n", args...) }

	line("Student %s (%s)", s.StudentNumber, s.Status)
	switch s.Status {
	case core.StatusInactive:
		line("Note: the student is inactive, so a run would not create an account.")
	case core.StatusPreEnrolled:
		line("Note: the student is pre-enrolled, so a run would not create an account yet.")
	}
	if missing {
		line("Note: the student is not in the latest import, so these details may be out of date.")
	}
	line("")

	table := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	for _, r := range result.Results {
		text := r.Value
		switch {
		case r.Err != nil:
			text = "FAILED: " + r.Err.Error()
		case r.Note != "":
			text = strings.TrimSpace(text + " (" + r.Note + ")")
		}
		_, _ = fmt.Fprintf(table, "%s\t%s\n", r.Key, text)
	}
	_ = table.Flush() // a strings.Builder never fails

	line("")
	switch {
	case result.UsernameKey != "":
		line("The other templates use the username %s, from %s.", result.Username, result.UsernameKey)
		line("It has not been checked against other accounts.")
	case result.Username != "":
		line("The other templates use the student's saved username, %s.", result.Username)
	case saved > 1:
		line("The student has several saved usernames, and only their accounts can show which one is right.")
	default:
		line("No username template works for this student.")
	}
	return b.String()
}
