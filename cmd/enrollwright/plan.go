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
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/lifecycle"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const planUsage = `Usage: enrollwright plan <command> --config PATH [--db PATH] [--secrets PATH]

Commands:
  create [--create-db] [--details] [--show-names] [--school-year YEAR]
      Import the SIS export and work out what a run would change, as "preview"
      does, then save it as a plan. The usernames of new accounts are saved too,
      for good, even if the plan is rejected. So look at a preview first.
  list
      List the plans, newest first.
  show ID [--details] [--show-names]
      Show one plan.
  approve ID --reason TEXT
      Approve a plan that is over a limit. The audit log records who did and why.
  reject ID [--reason TEXT]
      Reject a plan that has not started.

Don't put a student's name in a reason, because the audit log can't be changed.

A plan expires after 24 hours, or earlier when a newer import, a newer plan or a
change of the settings replaces it.

  --config PATH       The settings file
  --db PATH           The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH      The folder with the audit key, which also protects plans
                      against edits (default "` + defaultSecrets + `" in the current folder)
  --details           List every change, not only how many there are
  --show-names        Add names, usernames and email addresses
  --create-db         As in "preview"
  --school-year YEAR  As in "preview", but it must fit the date of the import

Exit codes of create: 0 nothing to change, 10 the plan is ready, 11 it needs
approval, 2 the export, settings or arguments were rejected, 1 any other error.
The other commands return 0, 2 for rejected settings or arguments, or 1.
`

type planOptions struct {
	previewOptions
	id     int64
	reason string
}

func runPlan(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return planCommand(ctx, args, stdout, stderr)
}

func planCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	wrongUsage := func(problem string) int {
		if problem != "" {
			_, _ = fmt.Fprintf(stderr, "enrollwright: %s\n\n", problem)
		}
		_, _ = fmt.Fprint(stderr, planUsage)
		return 2
	}
	if len(args) == 0 {
		return wrongUsage("")
	}
	command := args[0]
	flags := flag.NewFlagSet("plan "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, planUsage) }
	var opts planOptions
	flags.StringVar(&opts.settings, "config", "", "")
	flags.StringVar(&opts.database, "db", defaultDatabase, "")
	flags.StringVar(&opts.secrets, "secrets", defaultSecrets, "")
	needsID := true
	switch command {
	case "create", "show":
		flags.BoolVar(&opts.details, "details", false, "")
		flags.BoolVar(&opts.showNames, "show-names", false, "")
		if command == "create" {
			needsID = false
			flags.BoolVar(&opts.create, "create-db", false, "")
			flags.IntVar(&opts.schoolYear, "school-year", 0, "")
		}
	case "list":
		needsID = false
	case "approve", "reject":
		flags.StringVar(&opts.reason, "reason", "", "")
	default:
		return wrongUsage("")
	}
	others, err := parseAnywhere(flags, args[1:])
	if err != nil {
		return 2
	}
	switch {
	case opts.settings == "":
		return wrongUsage("--config is required")
	case !needsID && len(others) > 0:
		return wrongUsage("")
	case needsID && len(others) != 1:
		return wrongUsage("give the ID of one plan, as \"plan list\" shows it")
	case command == "approve" && strings.TrimSpace(opts.reason) == "":
		return wrongUsage("--reason is required")
	case !schoolYearOK(flags, opts.schoolYear, stderr):
		return 2
	}
	if needsID {
		if opts.id, err = strconv.ParseInt(others[0], 10, 64); err != nil || opts.id < 1 {
			return wrongUsage("the ID of a plan is a number, as \"plan list\" shows it")
		}
	}

	switch command {
	case "create":
		code, err := planCreate(ctx, opts, stdout, stderr)
		if err != nil {
			return previewFailed(err, stderr)
		}
		return code
	case "list":
		err = readPlans(ctx, opts, func(settings *config.Settings, _ *store.View, plans *planstore.Reader) error {
			return planList(ctx, plans, settings, stdout, stderr)
		})
	case "show":
		err = readPlans(ctx, opts, func(settings *config.Settings, view *store.View, plans *planstore.Reader) error {
			p, err := plans.Get(ctx, opts.id)
			if err != nil {
				return err
			}
			return printPlan(ctx, view, settings, p, plans, opts, stdout, stderr)
		})
	default:
		err = planDecide(ctx, command, opts, stdout)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		if _, invalid := errors.AsType[config.Problems](err); invalid {
			return 2
		}
		return 1
	}
	return 0
}

// planCreate returns the exit code if there is no error.
func planCreate(ctx context.Context, opts planOptions, stdout, stderr io.Writer) (code int, err error) {
	settings, err := config.Load(opts.settings)
	if err != nil {
		return 0, err
	}
	person, err := currentPerson()
	if err != nil {
		return 0, err
	}
	keys, err := secrets.Open(opts.secrets)
	if err != nil {
		return 0, err
	}
	db, err := openForImport(ctx, opts.database, opts.create)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	// Before the import, so that a lost key is noticed first.
	plans, err := planstore.Open(ctx, db, keys, settings, time.Now)
	if err != nil {
		return 0, err
	}
	made, created, err := savePlan(ctx, planInput{db, keys, settings, plans, person}, opts.previewOptions, stdout, stderr)
	if err != nil {
		return 0, err
	}
	for _, id := range created.Replaced {
		if _, err := fmt.Fprintf(stdout, "Plan %d has expired, because this is a newer look at the directory.\n", id); err != nil {
			return 0, err
		}
	}
	if created.ID == 0 {
		return 0, writePreview(made, opts.previewOptions, stdout, stderr)
	}
	if created.Kept {
		if _, err := fmt.Fprintf(stdout, "Plan %d has the same changes, so no new plan was saved.\n", created.ID); err != nil {
			return 0, err
		}
	}
	p, err := plans.Get(ctx, created.ID)
	if err != nil {
		return 0, err
	}
	if _, err := fmt.Fprintln(stdout); err != nil {
		return 0, err
	}
	if held := made.RolloverReport().Text(); held != "" {
		if _, err := fmt.Fprintln(stdout, held); err != nil {
			return 0, err
		}
	}
	if err := printPlan(ctx, &db.View, settings, p, &plans.Reader, opts, stdout, stderr); err != nil {
		return 0, err
	}
	if p.State == planstore.StateNeedsApproval {
		return previewCodes[preview.StatusNeedsApproval], nil
	}
	return previewCodes[preview.StatusReady], nil
}

// planInput is what making a plan needs. The database must be open for writing.
type planInput struct {
	db       *store.Store
	keys     *secrets.Store
	settings *config.Settings
	plans    *planstore.Store
	person   string
}

// savePlan imports the export and saves a plan. Of the options, it uses the
// secrets folder and the school year.
func savePlan(ctx context.Context, in planInput, opts previewOptions, stdout, stderr io.Writer) (*preview.Preview, planstore.Created, error) {
	fail := func(err error) (*preview.Preview, planstore.Created, error) { return nil, planstore.Created{}, err }
	made, yearProblem, err := previewIn(ctx, in.db, in.settings, opts, false, stdout, stderr)
	if err != nil {
		return fail(err)
	}
	if yearProblem != "" {
		return fail(fmt.Errorf("%w: %s Usernames are permanent, so a plan needs the right year", errWrongSchoolYear, yearProblem))
	}
	if made.Rollover.State == lifecycle.RolloverMissed {
		log, err := audit.Open(ctx, in.db, in.keys, time.Now)
		if err != nil {
			return fail(err)
		}
		if err := rollover.ReportMissed(ctx, in.db, log, in.settings, in.person, time.Now()); err != nil {
			return fail(err)
		}
	}
	if err := in.db.SaveSeen(ctx, made.Seen, time.Now()); err != nil {
		return fail(err)
	}
	schoolYear := opts.schoolYear
	if _, certain := rules.SchoolYearEnd(made.Import.ImportedAt, in.settings); schoolYear == 0 && !certain {
		// The date alone won't show it when the plan is applied. It is zero if
		// the SIS hasn't shown it either, because then no change needs it.
		schoolYear, _ = made.Rollover.SchoolYearEnd(made.Import.ImportedAt)
	}
	created, err := in.plans.Create(ctx, planstore.NewPlan{
		Checked: made.Checked, ImportID: made.Import.ID, Person: in.person, Usernames: made.Usernames,
		TargetNames: made.TargetNames, Groups: made.Groups, Servers: made.Servers, SchoolYear: schoolYear,
	})
	return made, created, err
}

func planDecide(ctx context.Context, command string, opts planOptions, stdout io.Writer) (err error) {
	settings, err := config.Load(opts.settings)
	if err != nil {
		return err
	}
	person, err := currentPerson()
	if err != nil {
		return err
	}
	keys, err := secrets.Open(opts.secrets)
	if err != nil {
		return err
	}
	db, err := store.OpenExisting(ctx, opts.database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	plans, err := planstore.Open(ctx, db, keys, settings, time.Now)
	if err != nil {
		return err
	}
	if command == "reject" {
		if err := plans.Reject(ctx, opts.id, person, opts.reason); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "Rejected plan %d. Its usernames stay saved for their students.\n", opts.id)
		return err
	}
	if err := plans.Approve(ctx, opts.id, person, opts.reason); err != nil {
		return err
	}
	p, err := plans.Get(ctx, opts.id)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Approved plan %d with %d changes, as %s. It expires on %s.\n",
		p.ID, p.Changes, person, localTime(p.Expires(), settings))
	return err
}

// readPlans opens the plans without the database's lock.
func readPlans(ctx context.Context, opts planOptions, use func(*config.Settings, *store.View, *planstore.Reader) error) (err error) {
	settings, err := config.Load(opts.settings)
	if err != nil {
		return err
	}
	keys, err := secrets.Open(opts.secrets)
	if err != nil {
		return err
	}
	view, err := store.OpenReadOnly(ctx, opts.database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, view.Close()) }()
	plans, err := planstore.NewReader(view, keys, settings, time.Now)
	if err != nil {
		return err
	}
	return use(settings, view, plans)
}

func planList(ctx context.Context, plans *planstore.Reader, settings *config.Settings, stdout, stderr io.Writer) error {
	list, err := plans.List(ctx)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		_, _ = fmt.Fprintln(stderr, "There are no plans yet.")
		return nil
	}
	t := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(t, "ID\tMADE\tSTATE\tCHANGES\tAPPROVED BY") // Flush reports any failure
	for _, p := range list {
		if p.Problem != nil {
			_, _ = fmt.Fprintf(t, "%d\t-\tunusable\t-\t-\n", p.ID)
			_, _ = fmt.Fprintf(stderr, "Plan %d: %v\n", p.ID, p.Problem)
			continue
		}
		approver := p.ApprovedBy
		if approver == "" {
			approver = "-"
		}
		_, _ = fmt.Fprintf(t, "%d\t%s\t%s\t%d\t%s\n", p.ID, p.CreatedAt.In(settings.District.Timezone).Format("2006-01-02 15:04"), p.State, p.Changes, approver)
	}
	return t.Flush()
}

func printPlan(ctx context.Context, view *store.View, settings *config.Settings, p *planstore.FullPlan, plans *planstore.Reader, opts planOptions, stdout, stderr io.Writer) error {
	contents := preview.Contents{
		Settings: settings, TargetNames: p.TargetNames, Students: map[string]core.Student{},
		Steps: p.Steps, Review: p.Review, Limits: []preview.LimitReport{},
	}
	var err error
	if contents.Import, err = view.Import(ctx, p.ImportID); err != nil {
		return err
	}
	students, err := view.Students(ctx)
	if err != nil {
		return err
	}
	for _, s := range students {
		contents.Students[s.StudentNumber] = s.Student
	}
	for _, l := range p.Limits {
		contents.Limits = append(contents.Limits, preview.LimitReport{
			Target: p.TargetNames[l.Target], Kind: l.Kind, Accounts: l.Count, ActiveAccounts: l.Active, Detail: l.Detail,
		})
	}
	report, err := preview.NewReport(contents, opts.showNames)
	if err != nil {
		return err
	}
	if opts.showNames {
		_, _ = fmt.Fprintln(stderr, privacyReminder)
	}

	made, err := plans.Progress(ctx, p)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("Plan %d: %s\nMade on %s by %s, from the import of %s on %s.\n", p.ID, p.State,
		localTime(p.CreatedAt, settings), p.CreatedBy, contents.Import.Source, localTime(contents.Import.ImportedAt, settings))
	if p.ApprovedBy != "" {
		header += fmt.Sprintf("Approved on %s by %s: %q\n", localTime(p.ApprovedAt, settings), p.ApprovedBy, p.ApprovalReason)
	}
	closing := fmt.Sprintf("%d changes.", p.Changes)
	switch p.State {
	case planstore.StateRejected:
		header += "Rejected by " + p.RejectedBy
		if p.ClosedReason != "" {
			header += fmt.Sprintf(": %q", p.ClosedReason)
		}
		header += "\n"
	case planstore.StateExpired:
		header += "It can't be used any more: " + p.ClosedReason + ".\n"
	case planstore.StateNeedsApproval:
		closing = fmt.Sprintf("%d changes need a person's approval before %s. To approve them, run \"enrollwright plan approve %d\" with --reason. No account was changed.",
			p.Changes, localTime(p.Expires(), settings), p.ID)
	case planstore.StateReady, planstore.StateApproved:
		closing = fmt.Sprintf("%d changes may be applied before %s. No account was changed. To apply them, run \"enrollwright apply %d\".",
			p.Changes, localTime(p.Expires(), settings), p.ID)
	case planstore.StateApplying, planstore.StatePartial:
		closing = fmt.Sprintf("%d of %d changes are made. To go on before %s, run \"enrollwright apply %d\".",
			len(made), p.Changes, localTime(p.Expires(), settings), p.ID)
	case planstore.StateApplied:
		closing = fmt.Sprintf("All %d changes are made.", p.Changes)
	}
	if _, err := fmt.Fprintln(stdout, header); err != nil {
		return err
	}
	return report.WriteSummary(stdout, opts.details, closing)
}

func localTime(t time.Time, settings *config.Settings) string {
	return t.In(settings.District.Timezone).Format("January 2, 2006 at 15:04")
}
