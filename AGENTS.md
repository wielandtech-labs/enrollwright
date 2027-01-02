# Guide for coding agents

Enrollwright creates, updates and disables student accounts from a school district's SIS export. A bug can lock thousands of students out, so prefer refusing to act over guessing.

## Before you start

1. Read the issue, then the section of `docs/SPEC.md` it names.
2. Check that every issue it depends on is closed.
3. If the issue is labeled `needs-human-input` and that input is missing, comment with what you need and stop.
4. If the spec and the issue disagree, ask in the issue. Do not choose.

## Rules that are never relaxed

- Never put real student data in code, tests, logs, issues or commits. Use `enrollwright devdata`.
- Never log, audit or print a password. Use `core.Secret`.
- Never add a way to delete an account.
- Never bypass `internal/guard`, and never add a setting that turns off a hard refusal.
- Match accounts by student number only, never by name.
- Never write to a real tenant except through the tests in issue #24.
- Do not copy code from another project without a person's approval, its source link and a license check. Enrollwright is AGPL-3.0-or-later.

## Commands

```sh
make check      # format, vet, lint, test, vulnerability scan
go test ./...   # tests only; use this on Windows
make test-browser  # dashboard in a real Chrome
make year       # a simulated school year; run it after changes to the engine
make ad-up      # start a throwaway Active Directory domain; needs Docker
make test-ad    # tests against that domain
make ad-down    # remove it
```

## Testing

Test with flat files first. `testdata/` holds a small fictional district: PowerSchool exports in, directory CSV files out. No AD, Entra or Google account is needed until a connector issue asks for one. `testdata/README.md` says what each file should produce.

## Layout

```text
cmd/enrollwright/            command line
internal/core/           shared types; standard library only
internal/config/         enrollwright.yaml
internal/store/          SQLite and migrations
internal/secrets/        credentials
internal/importer/       SIS files to core.Student
internal/rules/          templates, usernames, desired accounts
internal/lifecycle/      delays, graduates, rollover state
internal/rollover/       saved grades and state of the yearly rollover
internal/plan/           compare and order changes
internal/planstore/      saved plans, their states and approvals
internal/guard/          limits and refusals
internal/schedule/       which scheduled time is due
internal/preview/        what a run would do, read-only
internal/apply/          carry out plans
internal/rehearse/       compare a plan with what staff did by hand
internal/adopt/          link accounts that exist already
internal/audit/          append-only log
internal/alert/          which problems to tell people about, and the messages; no students in them
internal/alert/mail/     send alerts over SMTP
internal/alert/webhook/  send alerts as signed webhooks
internal/metrics/        numbers for a monitoring tool; no students in them
internal/passwords/      first passwords, their word lists and the printed sheet
internal/reset/          one student's new password in every target, and its retry
internal/helpdesk/       find students and reset passwords, by school
internal/connector/      ad, entra, google, file, contracttest
internal/connector/memory/  directories kept in memory, for tests only
internal/web/            dashboard
internal/winservice/     install and run as a Windows service
internal/devdata/        made-up students, exports and school years
packaging/               systemd unit
```

`rules`, `lifecycle`, `plan`, `guard`, `schedule` and `alert` itself are pure: no network, no database, no clock. Pass the time in.

## Core types

These are in `internal/core`. Changing them needs its own issue.

```go
type Student struct {
	StudentNumber string // permanent key; keep leading zeros
	Status        Status // active, inactive, pre_enrolled
	First, Middle, Last, Preferred string
	Grade         Grade
	School        string
	GradYear      int
	ExitDate      *time.Time
	ExitReason    string
	Extra         map[string]string
}

type Account struct {
	TargetID      string // the directory's own lasting ID
	StudentNumber string // empty if not linked
	Username      string
	Aliases       []string // other names that can't be given to anyone else
	Email         string
	Enabled       bool
	Placement     string
	Groups        []string
	Fields        map[string]string
	Privileged    bool   // has any admin role
	ReadOnly      bool   // managed by another system
	Version       string // changes whenever the account changes
}

type DesiredAccount struct {
	Target        string // the target's name in the settings
	StudentNumber string
	Username      string
	Email         string
	Enabled       bool
	Placement     string
	Groups        []string
	Fields        map[string]string // only fields Enrollwright owns
}

// create, update, move, disable, enable, set_password, add_group,
// remove_group, create_ou. There is no delete.
type ChangeKind string

type Change struct {
	ID            string // the same on every retry
	Kind          ChangeKind
	StudentNumber string
	TargetID      string
	Before, After map[string]string // use the Key constants and FieldKey
	Password      Secret // only for create and set_password
	BaseVersion   string
	Reason        string
}

type Result struct {
	TargetID string
	Version  string
}

type Capabilities struct {
	Changes []ChangeKind
}

type Reader interface {
	Name() string
	Capabilities() Capabilities
	List(ctx context.Context) ([]Account, error)
	Get(ctx context.Context, targetID string) (Account, error)
}

// OULister is implemented by a Reader whose target has OUs.
type OULister interface {
	// ListOUs returns the path of every OU, including empty ones, in the
	// same form as Account.Placement.
	ListOUs(ctx context.Context) ([]string, error)
}

// GroupLister is implemented by a Reader that can list the target's groups.
type GroupLister interface {
	// ListGroups returns the name of every group, including empty ones, in
	// the same form as Account.Groups. If there are none, the list is empty,
	// not nil.
	ListGroups(ctx context.Context) ([]string, error)
}

// StudentFinder is implemented by a Reader that can look up one student's accounts
// without listing all of them.
type StudentFinder interface {
	// FindStudent returns every account with exactly this student number, as Get
	// returns it. If there are none, the list is empty. A directory's search can lag
	// behind, so an account that was linked a short time ago can be missing.
	FindStudent(ctx context.Context, studentNumber string) ([]Account, error)
}

type Connector interface {
	Reader
	// Apply must be safe to call twice with the same Change.
	Apply(ctx context.Context, c Change) (Result, error)
}
```

Connectors report problems with `ErrNotFound`, `ErrStaleVersion`, `ErrRefused`, `ErrNewPlan` and `RetryableError`.

Preview and rehearsal code accepts `Reader`, so it cannot write. It may check whether the `Reader` is also an `OULister`, a `GroupLister` or a `preview.GroupChecker`, which only read.

A connector that supports `create_ou` must implement `OULister`. One `create_ou` makes one OU, and fails if the parent OU is missing.

Only a password reset uses `StudentFinder`. Runs, previews and plans list every account. A connector should implement it if its target can search by student number.

Enrollwright never creates groups. A connector whose target can list them should implement `GroupLister`, so that a missing group is reported before a run. If the target has groups that must not be changed, such as dynamic ones, it should also implement `preview.GroupChecker`.

## Finishing an issue

- One issue per pull request. Put `Closes #N` in the description.
- Every acceptance criterion has a test, or a note on how it was checked.
- `make check` passes.
- Add new dependencies only when needed. Give the reason and a license compatible with the AGPL 3.0.
- New source files start with `SPDX-License-Identifier: AGPL-3.0-or-later`, and commits are signed off (`git commit -s`).
- Behavior changes update `docs/SPEC.md` in the same pull request.
- A person reviews changes to `guard`, `apply`, `secrets`, `audit` and every connector.
