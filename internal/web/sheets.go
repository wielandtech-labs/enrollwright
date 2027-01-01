// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/helpdesk"
	"github.com/wielandtech-labs/enrollwright/internal/passwords"
)

// Sheets has the first passwords to print. Its errors must be safe to log.
type Sheets interface {
	SheetSchools(context.Context, helpdesk.Scope) ([]passwords.SchoolCount, error)
	// OpenSheet first records that the person gets the sheet. It can fail with
	// ErrBusy, helpdesk.ErrOtherSchool, passwords.ErrUnknownSchool, and with
	// passwords.ErrNothing, when the sheet still says who was left out.
	OpenSheet(ctx context.Context, who helpdesk.Person, school string) (*passwords.OpenedSheet, error)
	SheetsOpened(ctx context.Context, since time.Time) ([]passwords.OpenedBy, error)
}

const (
	// sheetNotice is how long the home page tells admins who opened a sheet.
	sheetNotice = 24 * time.Hour
	// maxSheetNotices keeps the home page short on the day when a district prints all
	// of them.
	maxSheetNotices = 20
)

// sheetNotices is who opened sheets lately.
type sheetNotices struct {
	List []passwords.OpenedBy // newest first
	More int                  // how many others there are
}

// sheetPolicy allows the sheet's own style and nothing else. The rest of the
// dashboard has its style in a file.
var sheetPolicy = func() string {
	sum := sha256.Sum256([]byte(passwords.SheetStyle))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'"
}()

func (s *Server) sheetsPage(w http.ResponseWriter, r *http.Request, v visitor) {
	s.showSheets(w, r, v, http.StatusOK, "")
}

func (s *Server) showSheets(w http.ResponseWriter, r *http.Request, v visitor, status int, note string) {
	const title = "Password sheets"
	schools, err := s.Sheets.SheetSchools(r.Context(), v.Desk)
	if err != nil {
		s.cantRead(w, r, v, title, err)
		return
	}
	s.render(w, status, "sheets.html", page{Title: title, Visitor: v, At: "/sheets", Note: note, Data: schools})
}

// openSheet is a POST, because it adds to the audit log. The browser gets the
// passwords only after that.
func (s *Server) openSheet(w http.ResponseWriter, r *http.Request, v visitor) {
	extend(w, waitForLock+time.Minute)
	// Unlike a change, it stops if the browser leaves.
	ctx, cancel := context.WithTimeout(r.Context(), waitForLock)
	defer cancel()
	school := r.PostFormValue("school")
	sheet, err := s.Sheets.OpenSheet(ctx, helpdesk.Person{Name: v.Name, ID: v.ID, Scope: v.Desk}, school)
	switch {
	case errors.Is(err, helpdesk.ErrOtherSchool), errors.Is(err, passwords.ErrUnknownSchool):
		// The same answer for both, but asking for a real school is recorded.
		if errors.Is(err, helpdesk.ErrOtherSchool) && s.failures[failedStudent].next(s.Now()) <= failureLimit {
			s.record(r.Context(), audit.Event{Kind: passwords.KindPrint, Person: v.Name, Result: audit.ResultRefused,
				Reason: "asked for the first passwords of school " + school + ", which is not theirs, " + v.ID})
		}
		s.showSheets(w, r, v, http.StatusNotFound, "There is no such school among yours.")
		return
	case errors.Is(err, passwords.ErrNothing):
		note := "There is nothing to print for this school. Passwords are erased 14 days after they were made."
		if sheet != nil {
			for _, left := range sheet.LeftOut() {
				note += " Left out: student " + strings.Join(left.Numbers, ", ") + ", because " + left.Why + "."
			}
		}
		s.showSheets(w, r, v, http.StatusNotFound, note)
		return
	case errors.Is(err, ErrBusy):
		s.showSheets(w, r, v, http.StatusServiceUnavailable, "A run is in progress, so the sheet could be incomplete. Try again in a few minutes.")
		return
	case err != nil:
		if r.Context().Err() == nil { // else the browser left
			s.Log.Print("can't open a password sheet: ", err)
		}
		s.showSheets(w, r, v, http.StatusServiceUnavailable, "The sheet can't be opened now. Enrollwright's output on the server has the reason.")
		return
	}

	h := w.Header()
	h.Set("Content-Security-Policy", sheetPolicy)
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(sheet.Page)))
	_, err = w.Write(sheet.Page)
	if err == nil {
		err = http.NewResponseController(w).Flush()
	}
	s.record(r.Context(), sheet.Result(err == nil && r.Context().Err() == nil))
}
