// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// Office does the work behind the pages about runs, plans and holds. All times are
// in the district's time zone.
//
// The methods that change something can fail with ErrBusy or a Refusal. Then nothing
// was changed. All other errors must be safe to log.
type Office interface {
	Home(context.Context) (*HomeData, error)
	Plans(context.Context) ([]planstore.Listed, error)
	// Plan fails with store.ErrNoPlan if there is none, and with a Refusal if it
	// can't be trusted.
	Plan(ctx context.Context, id int64) (*PlanData, error)
	Decide(context.Context, Decision) error
	Pending(context.Context) ([]PendingRow, error)
	Holds(context.Context) (*HoldsData, error)
	AddHold(context.Context, HoldForm) error
	EndHold(context.Context, HoldForm) error
	Review(context.Context) (*ReviewData, error)
	Rollover(context.Context) (*RolloverData, error)
	// FinishRollover ends one that can't be done in full.
	FinishRollover(ctx context.Context, person, reason string) error
	// Runs returns every run, newest first.
	Runs(context.Context) ([]RunRow, error)
	// Run fails with ErrNoRun if there is none.
	Run(ctx context.Context, id int64) (*RunData, error)
	// StartRun returns once the run is saved. The run goes on after that.
	StartRun(context.Context, RunForm) (StartedRun, error)
	// StopRun lets the run finish its current change.
	StopRun(ctx context.Context, person string, id int64) error
	Audit(context.Context, AuditForm) (*AuditData, error)
	Targets(context.Context) (*TargetsData, error)
	SwitchTarget(ctx context.Context, person string, target config.Target, name string, on bool) error
}

// Refusal says in a sentence why nothing was changed. The page shows it.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// HomeData is what the home page shows.
type HomeData struct {
	Import   *store.Import // the last one, or nil
	Run      *RunRow       // the last one of the background service, or nil
	Now      RunsNow
	Waiting  []planstore.Plan // need approval
	Open     []planstore.Plan // can be applied, or were started and are not finished
	Warnings []Warning
}

// Warning is something that a person should look at.
type Warning struct{ Text, Link, LinkText string }

// PlanData is a plan with everything in it.
type PlanData struct {
	planstore.Plan
	Report preview.Report // with names
	Now    RunsNow
	Made   []bool // whether each change was made; nil if the plan never started
}

// Disables is how many accounts the plan turns off.
func (p *PlanData) Disables() int {
	n := 0
	for _, c := range p.Report.Changes {
		if c.Kind == core.ChangeDisable {
			n++
		}
	}
	return n
}

// Decision is what a person decided about a plan.
type Decision struct {
	Plan              int64
	Approve           bool // or reject
	Person, Reason    string
	AccountsToTurnOff int // as the person typed it; only to approve
}

// PendingRow is a student whose accounts will be turned off.
type PendingRow struct {
	preview.WaitReport
	HoldUntil string // such as 2027-08-15; empty without a hold
}

// HoldsData is what the page of holds shows.
type HoldsData struct {
	Holds            []HoldRow
	Earliest, Latest string // the days that a new hold can last through
}

// HoldRow is one hold.
type HoldRow struct {
	preview.Student
	Until, Reason, Person string
	At                    time.Time
	Off                   bool // Enrollwright already turned off an account
}

// HoldForm is what a person typed to add or end a hold.
type HoldForm struct{ Person, Number, Until, Reason string }

// ReviewData is what the last run could not decide.
type ReviewData struct {
	At    time.Time // zero if there was no run yet
	Items []preview.ReviewReport
}

// RolloverData is how far the yearly rollover is.
type RolloverData struct {
	Year       int
	Text       []string // paragraphs
	NeedsHelp  bool     // a person has to do something
	Plan       *planstore.Plan
	Exceptions []preview.ReviewReport // of that plan

	Now            RunsNow
	CanPreview     bool   // there can be a plan for the rollover now
	CanFinish      bool   // it has started and is not finished
	ResetGrades    string // that an earlier plan of this rollover gives new passwords, such as "9,10"
	WantsPasswords bool   // the settings say that grades should be chosen
	// If a preview stopped because the SIS has not clearly moved, why that is, and the
	// year in which the new school year ends.
	NotMoved   string
	SchoolYear int
}

// AuditForm is a search in the audit log. Days are such as 2027-07-01, and the empty
// ones are left out.
type AuditForm struct {
	Number, From, To string
	Before           int64 // the last event of the page before
}

// AuditData is one page of the audit log, newest first.
type AuditData struct {
	Events []AuditRow
	More   bool
}

// AuditRow is one event.
type AuditRow struct {
	store.AuditEvent
	Time    time.Time
	Details []string // such as "enabled: true -> false"
}

// TargetsData is what the page of targets shows.
type TargetsData struct {
	Targets   []TargetRow
	AutoApply bool // the service applies plans that need no approval
}

// TargetRow is one target.
type TargetRow struct {
	Target config.Target
	Name   string // of the directory that the settings have now
	On     bool
	By     string
	At     time.Time
}

// waitForLock is the longest that a form may take. It has to wait for a run that
// uses the database.
const waitForLock = 45 * time.Second

// rowsPerPage keeps pages fast however long a list is.
const rowsPerPage = 100

// pager is one page of a list.
type pager struct {
	Total, First, Last int // rows, counted from 1
	Page, Pages        int
	Prev, Next         string // addresses, or empty
}

// paginate returns the rows of the page that the address asks for.
func paginate[T any](all []T, address *url.URL) ([]T, pager) {
	p := pager{Total: len(all), Pages: max(1, (len(all)+rowsPerPage-1)/rowsPerPage)}
	asked, _ := strconv.Atoi(address.Query().Get("page")) // zero if it isn't a number
	p.Page = min(max(asked, 1), p.Pages)
	from := (p.Page - 1) * rowsPerPage
	to := min(from+rowsPerPage, len(all))
	p.First, p.Last = min(from+1, to), to
	if p.Page > 1 {
		p.Prev = withQuery(address, "page", strconv.Itoa(p.Page-1))
	}
	if p.Page < p.Pages {
		p.Next = withQuery(address, "page", strconv.Itoa(p.Page+1))
	}
	return all[from:to], p
}

// withQuery returns the address with one value changed.
func withQuery(address *url.URL, key, value string) string {
	q := address.Query()
	q.Set(key, value)
	q.Del("done")
	return address.Path + "?" + q.Encode()
}

// choice is a filter with the values that the list has.
type choice struct {
	Name, Label, Value string
	Options            []option
}

// filters is the form above a list.
type filters struct {
	Path string // of the page with the list, which isn't always the one in the address
	List []choice
}

type option struct{ Value, Label string }

// newChoice keeps the rows that fit the filter in the address, and offers the values
// of all rows.
func newChoice[T any](rows []T, address *url.URL, name, label string, value func(T) string, show func(string) string) ([]T, choice) {
	c := choice{Name: name, Label: label, Value: address.Query().Get(name)}
	seen := map[string]bool{"": true}
	for _, row := range rows {
		if v := value(row); !seen[v] {
			seen[v] = true
			c.Options = append(c.Options, option{v, show(v)})
		}
	}
	slices.SortFunc(c.Options, func(x, y option) int { return strings.Compare(x.Label, y.Label) })
	if !seen[c.Value] {
		// The list has changed since. Say so with an empty result, not with every row.
		c.Options = append(c.Options, option{c.Value, show(c.Value)})
	}
	if c.Value == "" {
		return rows, c
	}
	var kept []T
	for _, row := range rows {
		if value(row) == c.Value {
			kept = append(kept, row)
		}
	}
	return kept, c
}

func same(text string) string { return text }

// oneLine makes a reason fit for the audit log. It returns nothing if it is too long.
func oneLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 500 {
		return ""
	}
	return text
}

// cantRead answers when a page has nothing to show.
func (s *Server) cantRead(w http.ResponseWriter, r *http.Request, v visitor, title string, err error) {
	if r.Context().Err() == nil { // else the browser left
		s.Log.Printf("can't show the page %q: %v", title, err)
	}
	s.render(w, http.StatusServiceUnavailable, "message.html", page{Title: title, Visitor: v,
		Note: "This can't be read now. Enrollwright's output on the server has the reason."})
}

// change does what a form asks for. It goes on if the browser leaves, and may take
// longer than the server's usual limits. If nothing was changed, it returns the
// status and the reason to show.
func (s *Server) change(w http.ResponseWriter, r *http.Request, do func(context.Context) error) (status int, note string) {
	extend(w, waitForLock+15*time.Second)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), waitForLock)
	defer cancel()
	err := do(ctx)
	refusal, refused := errors.AsType[Refusal](err)
	switch {
	case err == nil:
		return 0, ""
	case refused:
		return http.StatusConflict, string(refusal)
	case errors.Is(err, ErrBusy):
		return http.StatusServiceUnavailable, "A run is in progress, so nothing was changed. Try again in a few minutes."
	}
	s.Log.Print("a form of the dashboard failed: ", err)
	return http.StatusServiceUnavailable, "Something went wrong, and this may not be saved. Look at the list below before you try again. Enrollwright's output on the server has the reason."
}

// extend gives a slow answer more time. Not every ResponseWriter has limits.
func extend(w http.ResponseWriter, length time.Duration) {
	limit := time.Now().Add(length)
	control := http.NewResponseController(w)
	_ = control.SetReadDeadline(limit)
	_ = control.SetWriteDeadline(limit)
}

// done holds what a page says after a form worked. The address has only the key.
var done = map[string]string{
	"approved": "The plan is approved.",
	"rejected": "The plan is rejected.",
	"started":  "The run has started. It goes on if you close this page.",
	"other":    "Another run had started already, so nothing new was started. This is that run.",
	"stopping": "The run stops after the change that it is making.",
	"finished": "The rollover is finished. Later runs make the changes that are left, except new passwords.",
	"held":     "The hold is added.",
	"ended":    "The hold has ended. If a disable is due, the next plan has it.",
	"on":       "The target is turned on.",
	"off":      "The target is turned off.",
}

func doneNote(r *http.Request) string { return done[r.URL.Query().Get("done")] }
