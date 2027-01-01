// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
)

// browser is a real Chrome that shows the dashboard to an admin.
type browser struct {
	*site
	ctx      context.Context
	address  string
	problems []string // what the page's scripts and the content policy complain about
}

// newBrowser skips the test unless "make test-browser" runs it.
func newBrowser(t *testing.T) *browser {
	t.Helper()
	path := os.Getenv("ENROLLWRIGHT_TEST_BROWSER")
	if path == "" {
		t.Skip("run \"make test-browser\" to test with a real browser")
	}
	var b browser
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.ServeHTTP(w, r) }))
	t.Cleanup(server.Close)
	b.address = strings.Replace(server.URL, "127.0.0.1", "localhost", 1) // browsers trust it without a certificate
	b.site = newSiteAt(t, config.SignInGoogle, b.address)
	b.link = "once"

	options := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(path), chromedp.NoSandbox, chromedp.WindowSize(1280, 900))
	allocator, cancel := chromedp.NewExecAllocator(t.Context(), options...)
	t.Cleanup(cancel)
	ctx, cancel := chromedp.NewContext(allocator)
	t.Cleanup(cancel)
	err := chromedp.Listen(ctx, func(event any) { // starts the browser

		switch e := event.(type) {
		case *log.EventEntryAdded:
			if e.Entry.Source != log.EntrySourceNetwork { // a page with an error status
				b.problems = append(b.problems, e.Entry.Text)
			}
		case *runtime.EventExceptionThrown:
			b.problems = append(b.problems, e.ExceptionDetails.Text)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	b.ctx, cancel = context.WithTimeout(ctx, 2*time.Minute)
	t.Cleanup(cancel)
	call(&b, log.Enable, cdp.Empty{})
	b.open("/local-login?token=once")
	b.press("main button", kb.Enter)
	b.waitFor(`document.title.startsWith('Home')`)
	return &b
}

func (b *browser) run(actions ...chromedp.Action[chromedp.Void]) {
	b.t.Helper()
	if err := chromedp.Do(b.ctx, actions...); err != nil {
		b.t.Fatal(err)
	}
}

// read returns the value of an expression in the page.
func read[T any](b *browser, script string) T {
	b.t.Helper()
	value, err := chromedp.Run(b.ctx, chromedp.Evaluate[T](script, chromedp.EvalAwaitPromise))
	if err != nil {
		b.t.Fatal(err)
	}
	return value
}

// call sends the browser a command that only its protocol has.
func call[P any](b *browser, command cdp.Command[P, cdp.Empty], params P) {
	b.t.Helper()
	if _, err := chromedp.Call(b.ctx, command, params); err != nil {
		b.t.Fatal(err)
	}
}

func (b *browser) waitFor(condition string) {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
	defer cancel()
	for {
		ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](condition)) // fails while a page loads
		if ok && err == nil {
			return
		}
		if ctx.Err() != nil {
			b.t.Fatalf("%s is still false on this page:\n%s", condition, read[string](b, "document.location + '\\n' + document.body.innerText"))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (b *browser) open(path string) {
	b.t.Helper()
	b.run(chromedp.Navigate(b.address + path))
}

// press uses only the Tab key to get to an element, then presses other keys. The
// person must see where the focus is on the way.
func (b *browser) press(selector, keys string) {
	b.t.Helper()
	for range 100 {
		b.run(chromedp.KeyEvent(kb.Tab))
		if !read[bool](b, `(() => { const e = document.activeElement, s = getComputedStyle(e), r = e.getBoundingClientRect();
			// A date field shows the focus on its parts, such as the button for the calendar.
			return e === document.body || e.type === 'date' || s.outlineStyle !== 'none' && parseFloat(s.outlineWidth) >= 2 && r.width > 0 && r.right > 0 })()`) {
			b.t.Errorf("no visible focus on %s", read[string](b, "document.activeElement.outerHTML"))
		}
		if read[bool](b, fmt.Sprintf("document.activeElement.matches(%q)", selector)) {
			b.run(chromedp.KeyEvent(keys))
			return
		}
	}
	b.t.Fatalf("the Tab key does not reach %s", selector)
}

func TestOnlyWithKeys(t *testing.T) {
	b := newBrowser(t)
	// To the plan, from the home page and past the menu.
	b.press("a.skip", kb.Enter)
	b.press(`main a[href="/plans/7"]`, kb.Enter)
	b.waitFor(`document.title.startsWith('Plan 7')`)
	b.press("#approve-reason", "checked with the school")
	b.press("#accounts", "2")
	b.press(`form[action="/plans/7/approve"] button`, kb.Enter)
	b.waitFor(`document.querySelector('[role=status]').innerText === 'The plan is approved.'`)

	b.press(`nav a[href="/pending"]`, kb.Enter)
	b.waitFor(`document.title.startsWith('Pending')`)
	b.press(`main a[href="/holds?student=000123"]`, kb.Enter)
	b.waitFor(`document.title.startsWith('Holds')`)
	b.press("#until", "08152027")
	b.press("#reason", "summer school")
	b.press(`form[action="/holds/add"] button`, kb.Enter)
	b.waitFor(`document.querySelector('[role=status]').innerText === 'The hold is added.'`)
	b.press(`main a[href="/holds/end?student=000123"]`, kb.Enter)
	b.waitFor(`document.title.startsWith('End a hold')`)
	b.press("#reason", "back in school"+kb.Enter)
	b.waitFor(`document.title.startsWith('Holds')`)

	b.press(`nav a[href="/targets"]`, kb.Enter)
	b.waitFor(`document.title.startsWith('Targets')`)
	b.press("#looked0", " ")
	b.press(`section button`, kb.Enter)
	b.waitFor(`document.querySelector('[role=status]').innerText === 'The target is turned on.'`)

	who := "emergency link from root (uid 0)"
	want := []string{
		"7 approve=true by " + who + ": checked with the school (2)", "hold 000123 through 2027-08-15 by " + who + ": summer school",
		"end 000123 by " + who + ": back in school", "google google: example.org" + script + " on=true by " + who,
	}
	if !slices.Equal(b.office.asked, want) {
		t.Errorf("asked for %q\nwant %q", b.office.asked, want)
	}
	if len(b.problems) > 0 {
		t.Errorf("the browser complains: %q", b.problems)
	}
}

// A filter changes the list without loading the page again, and keeps the focus.
func TestFiltersInTheBrowser(t *testing.T) {
	b := newBrowser(t)
	b.office.changes = 250
	b.open("/plans")
	b.open("/plans/7")
	read[bool](b, "window.same = true")
	b.press("#f-school", "S2")
	rows := `document.querySelectorAll('#list tbody tr').length`
	b.waitFor("location.search === '?school=S2&change=&target=' && " + rows + " === 1")
	if !read[bool](b, `window.same && document.activeElement.id === 'f-school' && document.getElementById('count').innerText === '1 row'`) {
		t.Error("the page was loaded again, or the focus, the address or the count is wrong")
	}
	if kept := read[string](b, "JSON.stringify([sessionStorage, localStorage])"); strings.Contains(kept, "Li, ") || strings.Contains(kept, "<") && strings.Contains(kept, "table") {
		t.Errorf("the browser keeps the page, which has names in it: %.300s", kept)
	}
	b.run(chromedp.Evaluate[chromedp.Void]("history.back()"))
	b.waitFor("document.title.startsWith('Plans')")

	// Without scripts, the button does it.
	call(b, emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: true})
	b.open("/plans/7")
	b.press("#f-school", "S2")
	b.press(".filters button", kb.Enter)
	b.waitFor(rows + " === 1")
	call(b, emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{})
	if len(b.problems) > 0 {
		t.Errorf("the browser complains: %q", b.problems)
	}

	// If there is no list to show, the person sees why.
	b.open("/plans/7")
	b.office.readErr = errors.New("broken")
	b.press("#f-school", "S2")
	b.waitFor(`document.body.innerText.includes("This can't be read now")`)
	b.office.readErr = nil
	b.open("/plans/7")
	call(b, network.ClearBrowserCookies, cdp.Empty{})
	b.press("#f-school", "S2")
	b.waitFor(`document.title.startsWith('Sign in')`)
}

// A person starts, follows, stops and goes on with a run, with the Tab key only.
func TestRunsInTheBrowser(t *testing.T) {
	b := newBrowser(t)
	b.office.state = planstore.StateApproved
	heading := `document.querySelector('#run dd').innerText`
	b.press(`form[action="/plans/new"] button`, kb.Enter)
	b.waitFor(`document.title.startsWith('Run 3') && document.querySelector('[role=status]') && ` + heading + ` === 'Still going'`)
	// The page loads its state again and keeps the focus.
	b.press("#again", "")
	read[bool](b, "window.same = document.getElementById('run').marked = true")
	b.waitFor("window.same && !document.getElementById('run').marked")
	if !read[bool](b, "document.activeElement.id === 'again'") {
		t.Error("the focus is lost when the state is loaded again")
	}
	b.office.going = 0
	b.waitFor(heading + ` === 'Partly applied'`)
	if text := read[string](b, "document.body.innerText"); strings.Contains(text, "It goes on if you close this page") || !strings.Contains(text, "Not made") {
		t.Errorf("after the run, its page says:\n%s", text)
	}
	b.press(`form[action="/plans/7/apply"] button`, kb.Enter)
	b.waitFor(heading + ` === 'Still going'`)
	b.press(`form[action="/runs/3/stop"] button`, kb.Enter)
	b.waitFor(`location.search === '?done=stopping' && document.querySelector('[role=status]') !== null`)
	b.office.going = 0
	b.waitFor(heading + ` === 'Partly applied'`)

	b.press(`nav a[href="/rollover"]`, kb.Enter)
	b.waitFor(`document.title.startsWith('Rollover')`)
	b.press("#school-year", " ")
	b.press("#grade-11", " ")
	b.press(`form[action="/rollover/preview"] button`, kb.Enter)
	b.waitFor(`document.title.startsWith('Run 3')`)

	who := "emergency link from root (uid 0)"
	if len(b.office.asked) != 4 || !strings.HasPrefix(b.office.asked[2], "stop 3 by "+who) || !strings.HasSuffix(b.office.asked[3], "grades [9 10 11], year 2028") {
		t.Errorf("asked for %q", b.office.asked)
	}
	if len(b.problems) > 0 {
		t.Errorf("the browser complains: %q", b.problems)
	}
}

// The content policy has to allow the sheet's style. It can't be tested without a
// browser, which would only drop the style.
func TestSheetInTheBrowser(t *testing.T) {
	b := newBrowser(t)
	b.open("/sheets")
	// This browser shows one tab only.
	read[bool](b, `document.querySelector('form[target]').removeAttribute('target') === undefined`)
	b.press(`form[action="/sheets/open"] button`, kb.Enter)
	b.waitFor(`document.title === 'First passwords, school 100'`)
	if got := read[string](b, `getComputedStyle(document.querySelector('.slip')).borderTopStyle + ' ' + getComputedStyle(document.querySelector('.slips')).display`); got != "dashed grid" {
		t.Errorf("the sheet has lost its style: %s", got)
	}
	call(b, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Media: "print"})
	if got := read[string](b, `getComputedStyle(document.querySelector('.note')).display`); got != "none" {
		t.Errorf("the note is printed: %s", got)
	}
	if len(b.problems) > 0 {
		t.Errorf("the browser complains: %q", b.problems)
	}
}

func TestAccessibility(t *testing.T) {
	b := newBrowser(t)
	axe, err := os.ReadFile("testdata/axe-core/axe.min.js")
	if err != nil {
		t.Fatal(err)
	}
	b.office.changes = 250
	check := func(name string) {
		t.Helper()
		b.run(chromedp.Evaluate[chromedp.Void](string(axe)))
		found := read[string](b, `axe.run({runOnly: ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa']})
			.then(r => JSON.stringify({passes: r.passes.length, violations: r.violations.map(v => v.id + ': ' + v.help + ': ' + v.nodes.length + ' times, such as ' + v.nodes[0].html + ' ' + v.nodes[0].failureSummary)}))`)
		var result struct {
			Passes     int
			Violations []string
		}
		if err := json.Unmarshal([]byte(found), &result); err != nil {
			t.Fatal(err)
		}
		if result.Passes < 5 {
			t.Errorf("%s: only %d rules passed, so the check did not work", name, result.Passes)
		}
		for _, v := range result.Violations {
			t.Errorf("%s: %s", name, v)
		}
		if wide := read[int](b, "document.documentElement.scrollWidth - innerWidth"); wide > 0 {
			t.Errorf("%s: the page is %d pixels wider than the window", name, wide)
		}
	}
	pages := append([]string{"/passwords", "/plans/9", "/plans/7?school=gone", "/plans?done=approved"}, officePages...)
	for _, scheme := range []string{"light", "dark"} {
		for _, width := range []int64{1280, 320} { // a small window is the same as a page made four times as large
			call(b, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}}})
			b.run(chromedp.EmulateViewport(width, 900))
			for _, path := range pages {
				b.open(path)
				check(fmt.Sprintf("%s, %s, %d pixels", path, scheme, width))
			}
			b.office.going = 3
			for _, path := range []string{"/", "/rollover", "/runs/3?done=started"} {
				b.open(path)
				check(fmt.Sprintf("%s during a run, %s, %d pixels", path, scheme, width))
			}
			b.office.going = 0
			b.open("/sheets")
			read[bool](b, `(() => { const f = document.querySelector('form[target]'); f.target = ''; f.submit(); return true })()`)
			b.waitFor(`document.title === 'First passwords, school 100'`)
			check(fmt.Sprintf("the sheet, %s, %d pixels", scheme, width))
		}
	}
	call(b, network.ClearBrowserCookies, cdp.Empty{})
	for _, path := range []string{"/sign-in", "/local-login?token=x"} {
		b.open(path)
		check(path)
	}
}
