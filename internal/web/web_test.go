// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const (
	base       = "https://enrollwright.example.org"
	source     = "https://example.org/source/abc123"
	tenant     = "bbbbbbbb-0000-4000-8000-000000000001"
	adminGroup = "aaaaaaaa-0000-4000-8000-000000000001"
	viewGroup  = "aaaaaaaa-0000-4000-8000-000000000002"
)

// idp is a sign-in provider that says whatever the test wants.
type idp struct {
	*httptest.Server
	key    *rsa.PrivateKey
	signer *rsa.PrivateKey // signs the tokens; the same as key unless a test changes it
	claims map[string]any  // added to, or replacing, the standard ones
	fail   string          // an error code from the token address
	query  url.Values      // what the browser was sent to the provider with
	issuer string
	now    func() time.Time
}

var testKeys = func() (keys [2]*rsa.PrivateKey) {
	for i := range keys {
		var err error
		if keys[i], err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
	}
	return keys
}()

func newIDP(t *testing.T) *idp {
	p := &idp{key: testKeys[0], signer: testKeys[0]}
	b64 := base64.RawURLEncoding.EncodeToString
	answer := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize",
			"token_endpoint": p.URL + "/token", "jwks_uri": p.URL + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256", "HS256", "none"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"keys": []any{map[string]any{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k",
			"n": b64(p.key.N.Bytes()), "e": b64(big.NewInt(int64(p.key.E)).Bytes())}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		challenge := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if p.fail == "" && (r.PostFormValue("client_secret") != "s3cret" || r.PostFormValue("code") != "good" ||
			b64(challenge[:]) != p.query.Get("code_challenge")) {
			p.fail = "invalid_grant"
		}
		if p.fail != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			answer(w, map[string]any{"error": p.fail, "error_description": "about ada.lovelace@example.org"})
			return
		}
		answer(w, map[string]any{"access_token": "x", "token_type": "Bearer", "id_token": p.token(t)})
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	p.issuer = p.URL
	return p
}

func (p *idp) token(t *testing.T) string {
	claims := map[string]any{"iss": p.issuer, "aud": "app-1", "sub": "sub-1", "nonce": p.query.Get("nonce"),
		"iat": p.now().Unix(), "exp": p.now().Add(time.Hour).Unix()}
	maps.Copy(claims, p.claims)
	part := func(v any) string {
		data, err := json.Marshal(v)
		if err != nil {
			t.Error(err)
		}
		return base64.RawURLEncoding.EncodeToString(data)
	}
	text := part(map[string]any{"alg": "RS256", "kid": "k"}) + "." + part(claims)
	sum := sha256.Sum256([]byte(text))
	signature, err := rsa.SignPKCS1v15(nil, p.signer, crypto.SHA256, sum[:])
	if err != nil {
		t.Error(err)
	}
	return text + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// site is a dashboard with one browser.
type site struct {
	*Server
	t        *testing.T
	idp      *idp
	time     time.Time
	roles    map[config.Role][]string
	helpDesk []config.HelpDesk
	desk     fakeDesk
	office   fakeOffice
	sheets   fakeSheets
	rolesOK  error
	events   []audit.Event
	saveErr  error
	link     string // the one emergency link that works
	cookies  map[string]string
	log      bytes.Buffer
}

func newSite(t *testing.T, kind config.SignInProvider) *site {
	t.Helper()
	return newSiteAt(t, kind, base)
}

func newSiteAt(t *testing.T, kind config.SignInProvider, address string) *site {
	t.Helper()
	b := &site{t: t, idp: newIDP(t), time: time.Date(2027, 7, 1, 12, 0, 0, 0, time.UTC), cookies: map[string]string{}}
	settings := config.DashboardServer{URL: address, SignIn: kind, ClientID: "app-1"}
	if kind == config.SignInGoogle {
		settings.Domain = "example.org"
		b.roles = map[config.Role][]string{config.RoleAdmin: {"boss@example.org"}, config.RoleViewer: {"tech@example.org"}}
		b.idp.claims = map[string]any{"hd": "example.org", "email": "Tech@example.org", "email_verified": true}
	} else {
		settings.Tenant = tenant
		b.roles = map[config.Role][]string{config.RoleAdmin: {adminGroup}, config.RoleViewer: {viewGroup}}
		b.idp.claims = map[string]any{"tid": tenant, "oid": "oid-1", "preferred_username": "tech@example.org",
			"groups": []string{viewGroup}}
	}
	now := func() time.Time { return b.time }
	b.idp.now = now
	var err error
	b.Server, err = New(Options{
		Settings: settings, ClientSecret: core.NewSecret("s3cret"), Version: "v1", SourceURL: source, Now: now,
		Log: log.New(&b.log, "", 0),
		Access: func() (config.Access, error) {
			return config.Access{Roles: b.roles, HelpDesk: b.helpDesk}, b.rolesOK
		},
		HelpDesk: &b.desk, Office: &b.office, Sheets: &b.sheets,
		Record: func(_ context.Context, e audit.Event) error {
			if b.saveErr == nil {
				b.events = append(b.events, e)
			}
			return b.saveErr
		},
		UseLink: func(_ context.Context, token string) (string, error) {
			if token == "" || token != b.link {
				return "", store.ErrLinkNotValid
			}
			b.link = ""
			return "root (uid 0)", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	b.provider.issuer = b.idp.URL
	b.tickets.pause = 0
	return b
}

// send makes one request the way a browser does, without following redirects.
func (b *site) send(method, target string, form url.Values, change ...func(*http.Request)) *http.Response {
	b.t.Helper()
	r := httptest.NewRequest(method, strings.TrimPrefix(target, base), strings.NewReader(form.Encode()))
	r.Host = strings.TrimPrefix(base, "https://")
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", base)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	for name, value := range b.cookies {
		r.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	for _, f := range change {
		f(r)
	}
	w := httptest.NewRecorder()
	b.ServeHTTP(w, r)
	res := w.Result()
	for _, c := range res.Cookies() {
		if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" || !strings.HasPrefix(c.Name, "__Host-") {
			b.t.Errorf("cookie %v is not protected", c)
		}
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c.Value
		}
	}
	return res
}

func (b *site) get(target string) *http.Response { b.t.Helper(); return b.send("GET", target, nil) }

func body(t *testing.T, res *http.Response) string {
	t.Helper()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// atProvider follows the redirect to the provider and returns the callback that
// it sends the browser to.
func (b *site) atProvider(res *http.Response) string {
	b.t.Helper()
	to, err := res.Location()
	if err != nil || !strings.HasPrefix(to.String(), b.idp.URL+"/authorize?") {
		b.t.Fatalf("status %d to %v, want the provider (%v)", res.StatusCode, to, err)
	}
	b.idp.query = to.Query()
	return "/auth/callback?" + url.Values{"code": {"good"}, "state": {b.idp.query.Get("state")}}.Encode()
}

// signIn goes through the whole sign-in and returns the last answer.
func (b *site) signIn() *http.Response {
	b.t.Helper()
	return b.get(b.atProvider(b.get("/auth/start?next=/")))
}

func (b *site) wantRedirect(res *http.Response, to string) {
	b.t.Helper()
	if got := res.Header.Get("Location"); res.StatusCode != http.StatusSeeOther || got != to {
		b.t.Errorf("status %d to %q, want a redirect to %q", res.StatusCode, got, to)
	}
}

func (b *site) wantStatus(res *http.Response, status int) {
	b.t.Helper()
	if res.StatusCode != status {
		b.t.Errorf("status %d, want %d", res.StatusCode, status)
	}
}

func (b *site) wantEvent(result audit.Result, person, reason string) {
	b.t.Helper()
	if len(b.events) == 0 {
		b.t.Fatal("nothing was audited")
	}
	e := b.events[len(b.events)-1]
	if e.Kind != KindSignIn || e.Result != result || e.Person != person || !strings.Contains(e.Reason, reason) {
		b.t.Errorf("event %+v, want %s by %s: ...%s...", e, result, person, reason)
	}
}

func TestSignIn(t *testing.T) {
	for kind, who := range map[config.SignInProvider][2]string{
		config.SignInMicrosoft: {"tech@example.org", "Microsoft oid-1"},
		config.SignInGoogle:    {"Tech@example.org", "Google sub-1"},
	} {
		t.Run(string(kind), func(t *testing.T) {
			b := newSite(t, kind)
			b.wantRedirect(b.get("/?a=b"), "/sign-in?next=%2F%3Fa%3Db")
			if text := body(t, b.get("/sign-in?next=%2F%3Fa%3Db")); !strings.Contains(text, `href="/auth/start?next=%2F%3Fa%3Db"`) {
				t.Errorf("the sign-in page loses the address:\n%s", text)
			}
			back := b.atProvider(b.get("/auth/start?next=%2F%3Fa%3Db"))
			q := b.idp.query
			if q.Get("redirect_uri") != base+"/auth/callback" || q.Get("code_challenge_method") != "S256" ||
				q.Get("nonce") == "" || q.Get("prompt") != "select_account" || q.Get("client_id") != "app-1" {
				t.Errorf("sent to the provider with %v", q)
			}
			b.wantRedirect(b.get(back), "/?a=b")
			b.wantEvent(audit.ResultOK, who[0], "signed in as viewer, "+who[1])
			if len(b.cookies) != 1 {
				t.Errorf("cookies left: %v", b.cookies)
			}
			res := b.get("/")
			b.wantStatus(res, http.StatusOK)
			if text := body(t, res); !strings.Contains(text, who[0]+" (viewer)") {
				t.Errorf("the home page doesn't show who signed in:\n%s", text)
			}
			b.wantStatus(b.get(back), http.StatusBadRequest) // the same answer again

			old := maps.Clone(b.cookies)
			b.wantRedirect(b.send("POST", "/sign-out", nil), "/sign-in")
			b.cookies = old
			b.wantRedirect(b.get("/"), "/sign-in?next=%2F")
		})
	}
}

// Each case changes one thing about a sign-in that would otherwise work.
func TestRefusedSignIns(t *testing.T) {
	claim := func(name string, value any) func(*site) {
		return func(b *site) { b.idp.claims[name] = value }
	}
	ms, g := config.SignInMicrosoft, config.SignInGoogle
	tests := []struct {
		name   string
		kind   config.SignInProvider
		change func(*site)
		reason string
	}{
		{"another tenant", ms, claim("tid", "cccccccc-0000-4000-8000-000000000001"), "not in the district's tenant"},
		{"no tenant", ms, claim("tid", nil), "not in the district's tenant"},
		{"another tenant's issuer", ms, func(b *site) { b.idp.issuer = "https://login.microsoftonline.com/other/v2.0" }, "not valid"},
		{"another domain", g, claim("hd", "example.com"), "not in the district's domain"},
		{"a personal account", g, claim("hd", nil), "not in the district's domain"},
		{"a personal account with a district address", g, func(b *site) {
			delete(b.idp.claims, "hd")
			b.idp.claims["email"] = "boss@example.org"
		}, "not in the district's domain"},
		{"unverified address", g, claim("email_verified", false), "no verified email"},
		{"another app", ms, claim("aud", "app-2"), "not valid"},
		{"another nonce", ms, claim("nonce", "x"), "for another sign-in"},
		{"no nonce", ms, claim("nonce", nil), "for another sign-in"},
		{"expired token", ms, claim("exp", 1), "not valid"},
		{"another key", ms, func(b *site) { b.idp.signer = testKeys[1] }, "not valid"},
		{"no object ID", ms, claim("oid", nil), "who signed in"},
		{"too many groups", ms, func(b *site) {
			delete(b.idp.claims, "groups")
			b.idp.claims["_claim_names"] = map[string]any{"groups": "src1"}
			b.idp.claims["_claim_sources"] = map[string]any{"src1": map[string]any{"endpoint": "https://graph.windows.net/x"}}
		}, "too many groups"},
		{"no groups", ms, claim("groups", nil), "no role for Microsoft oid-1"},
		{"other groups", ms, claim("groups", []string{tenant}), "no role for Microsoft oid-1"},
		{"an email is not enough for Microsoft", ms, func(b *site) {
			b.roles[config.RoleAdmin] = []string{"tech@example.org"}
			b.idp.claims["groups"] = []string{}
			b.idp.claims["email"] = "tech@example.org"
			b.idp.claims["email_verified"] = true
		}, "no role"},
		{"a group is not enough for Google", g, func(b *site) {
			b.roles = map[config.Role][]string{config.RoleAdmin: {adminGroup}}
			b.idp.claims["groups"] = []string{adminGroup}
		}, "no role for Google sub-1"},
		{"someone without a role", g, claim("email", "student@example.org"), "no role for Google sub-1"},
		{"wrong client secret", ms, func(b *site) { b.idp.fail = "invalid_client" }, "client secret"},
		{"wrong code", ms, func(b *site) { b.idp.fail = "invalid_grant" }, "the code"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newSite(t, tt.kind)
			tt.change(b)
			b.wantStatus(b.signIn(), http.StatusForbidden)
			b.wantEvent(audit.ResultRefused, "unknown", tt.reason)
			if len(b.cookies) != 0 || len(b.sessions.all) != 0 {
				t.Errorf("a session was started: %v", b.cookies)
			}
			for _, text := range []string{b.log.String(), b.events[0].Reason} {
				if strings.Contains(text, "@") || strings.Contains(text, "s3cret") {
					t.Errorf("an address or secret was recorded: %s", text)
				}
			}
		})
	}
}

func TestCallbackNeedsItsOwnBrowser(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	back := b.atProvider(b.get("/auth/start"))
	mine := b.cookies
	for _, change := range map[string]func(){
		"another browser": func() { b.cookies = map[string]string{} },
		"changed cookie": func() {
			for name, value := range mine {
				first := "A"
				if value[:1] == first {
					first = "B"
				}
				b.cookies = map[string]string{name: first + value[1:]}
			}
		},
		"too late": func() { b.cookies = maps.Clone(mine); b.time = b.time.Add(flowLife) },
	} {
		before := b.time
		change()
		b.wantStatus(b.get(back), http.StatusBadRequest)
		b.wantEvent(audit.ResultFailed, "unknown", "did not start the sign-in")
		b.time = before
	}
	b.cookies = mine
	b.wantStatus(b.get("/auth/callback?error=access_denied&state="+b.idp.query.Get("state")), http.StatusForbidden)
	b.wantEvent(audit.ResultRefused, "unknown", "canceled")
	b.wantStatus(b.get("/auth/callback"), http.StatusBadRequest)
}

// Nobody gets in without an audit event.
func TestNoSignInWithoutAudit(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	b.saveErr = errors.New("disk full")
	b.wantStatus(b.signIn(), http.StatusServiceUnavailable)
	b.link = "made-up"
	b.wantStatus(b.send("POST", "/local-login", url.Values{"token": {"made-up"}}), http.StatusServiceUnavailable)
	if len(b.sessions.all) != 0 {
		t.Error("a session was started")
	}
}

func TestProviderUnreachable(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	good := b.provider.issuer
	b.provider.issuer = "http://127.0.0.1:1"
	b.wantStatus(b.get("/auth/start"), http.StatusServiceUnavailable)
	b.provider.issuer = good
	b.wantStatus(b.get("/auth/start"), http.StatusServiceUnavailable) // not asked again yet
	b.time = b.time.Add(providerRetry)
	b.wantRedirect(b.signIn(), "/")
}

// Removing someone's role takes effect within 15 minutes, wherever it is removed.
func TestRemovedRole(t *testing.T) {
	t.Run("in the settings", func(t *testing.T) {
		b := newSite(t, config.SignInGoogle)
		b.signIn()
		b.wantStatus(b.get("/"), http.StatusOK)
		b.roles = map[config.Role][]string{config.RoleAdmin: {"boss@example.org"}}
		b.wantStatus(b.get("/"), http.StatusForbidden)
		b.wantEvent(audit.ResultRefused, "Tech@example.org", "no longer has a role")
		b.wantRedirect(b.get("/"), "/sign-in?next=%2F")
	})
	t.Run("at the provider", func(t *testing.T) {
		b := newSite(t, config.SignInMicrosoft)
		b.signIn()
		b.idp.claims["groups"] = []string{}
		b.time = b.time.Add(recheckAfter - time.Second)
		b.wantStatus(b.get("/"), http.StatusOK)
		b.time = b.time.Add(time.Second)
		res := b.get("/")
		b.wantRedirect(res, "/auth/start?silent=1&next=%2F")
		back := b.atProvider(b.get(res.Header.Get("Location")))
		if q := b.idp.query; q.Get("prompt") != "none" || q.Get("login_hint") != "tech@example.org" {
			t.Errorf("sent to the provider with %v", q)
		}
		b.wantRedirect(b.get(back), "/")
		b.wantStatus(b.get("/"), http.StatusForbidden)
		b.wantEvent(audit.ResultRefused, "tech@example.org", "no longer has a role")
	})
	// A form can still be sent for a few minutes, but never after 15.
	t.Run("forms", func(t *testing.T) {
		b := newSite(t, config.SignInMicrosoft)
		b.signIn()
		mux, err := b.mux([]route{{"POST", "/form", accessViewer, func(w http.ResponseWriter, _ *http.Request, _ visitor) {}}})
		if err != nil {
			t.Fatal(err)
		}
		b.handler = mux
		b.time = b.time.Add(recheckLimit - time.Second)
		b.wantStatus(b.send("POST", "/form", nil), http.StatusOK)
		b.time = b.time.Add(time.Second)
		b.wantStatus(b.send("POST", "/form", nil), http.StatusForbidden)
	})
	if recheckLimit > 15*time.Minute || recheckAfter > recheckLimit {
		t.Error("docs/SPEC.md promises 15 minutes")
	}
}

func TestSilentConfirmation(t *testing.T) {
	start := func(t *testing.T) (b *site, back string) {
		b = newSite(t, config.SignInMicrosoft)
		b.signIn()
		b.time = b.time.Add(recheckAfter)
		return b, b.atProvider(b.get("/auth/start?silent=1&next=/"))
	}
	t.Run("goes on", func(t *testing.T) {
		b, back := start(t)
		b.idp.claims["groups"] = []string{adminGroup}
		b.wantRedirect(b.get(back), "/")
		if text := body(t, b.get("/")); !strings.Contains(text, "(admin)") {
			t.Errorf("the new role is not used:\n%s", text)
		}
		if len(b.events) != 1 {
			t.Errorf("%d events, want only the sign-in", len(b.events))
		}
	})
	t.Run("the provider wants to ask", func(t *testing.T) {
		b, _ := start(t)
		b.wantStatus(b.get("/auth/callback?error=login_required&state="+b.idp.query.Get("state")), http.StatusOK)
		if len(b.sessions.all) != 0 || len(b.events) != 1 {
			t.Errorf("sessions %v, events %v", b.sessions.all, b.events)
		}
	})
	t.Run("closed account", func(t *testing.T) {
		b, back := start(t)
		b.idp.fail = "invalid_grant"
		b.wantStatus(b.get(back), http.StatusForbidden)
		b.wantRedirect(b.get("/"), "/sign-in?next=%2F")
	})
	t.Run("someone else", func(t *testing.T) {
		b, back := start(t)
		b.idp.claims["oid"] = "oid-2"
		b.idp.claims["groups"] = []string{adminGroup}
		b.wantStatus(b.get(back), http.StatusOK)
		b.wantEvent(audit.ResultRefused, "unknown", "different account")
		b.wantRedirect(b.get("/"), "/sign-in?next=%2F")
	})
	t.Run("signed out meanwhile", func(t *testing.T) {
		b, back := start(t)
		b.send("POST", "/sign-out", nil)
		b.wantStatus(b.get(back), http.StatusOK)
		b.wantRedirect(b.get("/"), "/sign-in?next=%2F")
	})
	t.Run("an older answer arrives last", func(t *testing.T) {
		b, older := start(t)
		olderQuery := b.idp.query
		b.time = b.time.Add(time.Minute)
		b.wantRedirect(b.get(b.atProvider(b.get("/auth/start?silent=1&next=/"))), "/")
		b.idp.query = olderQuery
		b.idp.claims["groups"] = []string{adminGroup}
		b.wantRedirect(b.get(older), "/")
		if text := body(t, b.get("/")); !strings.Contains(text, "(viewer)") {
			t.Errorf("the older answer was used:\n%s", text)
		}
	})
	// The provider looks at the groups when the browser gets there, not when it
	// comes back.
	t.Run("a slow answer", func(t *testing.T) {
		b, back := start(t)
		b.time = b.time.Add(flowLife - time.Second)
		b.wantRedirect(b.get(back), "/")
		b.wantStatus(b.get("/"), http.StatusOK)
		b.time = b.time.Add(time.Second)
		b.wantRedirect(b.get("/"), "/auth/start?silent=1&next=%2F")
	})
	t.Run("an emergency session", func(t *testing.T) {
		b := newSite(t, config.SignInMicrosoft)
		b.signIn()
		back := b.atProvider(b.get("/auth/start?silent=1&next=/"))
		b.link = "made-up"
		b.send("POST", "/local-login", url.Values{"token": {"made-up"}})
		b.wantRedirect(b.get("/auth/start?silent=1&next=/"), "/sign-in?next=%2F")
		b.wantStatus(b.get(back), http.StatusOK)
		b.wantRedirect(b.get("/"), "/sign-in?next=%2F")
	})
	t.Run("without a session", func(t *testing.T) {
		b := newSite(t, config.SignInMicrosoft)
		b.wantRedirect(b.get("/auth/start?silent=1&next=/"), "/sign-in?next=%2F")
	})
}

// The first sign-in counts from when it started, too.
func TestSlowSignIn(t *testing.T) {
	b := newSite(t, config.SignInMicrosoft)
	back := b.atProvider(b.get("/auth/start?next=/"))
	b.time = b.time.Add(flowLife - time.Second)
	b.wantRedirect(b.get(back), "/")
	b.time = b.time.Add(time.Second)
	b.wantRedirect(b.get("/"), "/auth/start?silent=1&next=%2F")
}

func TestSigningInAgainEndsTheOldSession(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	b.signIn()
	old := maps.Clone(b.cookies)
	b.signIn()
	b.wantStatus(b.get("/"), http.StatusOK)
	b.cookies = old
	b.wantRedirect(b.get("/"), "/sign-in?next=%2F")
}

func TestHighestRoleWins(t *testing.T) {
	b := newSite(t, config.SignInMicrosoft)
	b.roles[config.RoleOperator] = []string{tenant}
	b.idp.claims["groups"] = []string{viewGroup, strings.ToUpper(adminGroup), tenant}
	b.signIn()
	for range 20 { // the order of a map is random
		if text := body(t, b.get("/")); !strings.Contains(text, "(admin)") {
			t.Fatalf("not an admin:\n%s", text)
		}
	}
}

// Another website can make a browser start sign-ins, but not until its cookies
// are too long to send.
func TestOpenSignInsAreLimited(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	for range 50 {
		b.get("/auth/start?next=/" + strings.Repeat("a", 1000))
		if len(b.cookies) > maxFlows {
			t.Fatalf("%d cookies", len(b.cookies))
		}
	}
	b.wantRedirect(b.signIn(), "/")
}

func TestLongFormsAreRefused(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	b.link = "made-up"
	b.wantStatus(b.send("POST", "/local-login", url.Values{"a": {strings.Repeat("a", maxBody)}, "token": {"made-up"}}), http.StatusForbidden)
	if b.link == "" {
		t.Error("a form that is too long was read")
	}
}

func TestSessionsEnd(t *testing.T) {
	t.Run("idle", func(t *testing.T) {
		b := newSite(t, config.SignInGoogle)
		b.signIn()
		b.time = b.time.Add(sessionIdle)
		b.wantRedirect(b.get("/"), "/sign-in?next=%2F")
		b.wantStatus(b.send("POST", "/sign-out", nil), http.StatusSeeOther)
	})
	t.Run("after a day's work", func(t *testing.T) {
		b := newSite(t, config.SignInGoogle)
		b.signIn()
		ends := b.time.Add(sessionLife)
		for b.time.Before(ends) {
			if to := b.get("/").Header.Get("Location"); to != "" {
				b.wantRedirect(b.get(b.atProvider(b.get(to))), "/")
			}
			b.wantStatus(b.get("/"), http.StatusOK)
			b.time = b.time.Add(20 * time.Minute)
		}
		b.wantRedirect(b.get("/"), "/sign-in?next=%2F")
	})
}

func TestEmergencyLink(t *testing.T) {
	b := newSite(t, config.SignInMicrosoft)
	b.link = "made-up"
	link := LocalLoginURL(base, "made-up")
	for range 2 { // looking at the page doesn't use the link up
		if text := body(t, b.get(link)); !strings.Contains(text, `value="made-up"`) {
			t.Fatalf("no form:\n%s", text)
		}
	}
	form := url.Values{"token": {"made-up"}}
	b.wantRedirect(b.send("POST", "/local-login", form), "/")
	b.wantEvent(audit.ResultOK, "emergency link from root (uid 0)", "signed in as admin with an emergency link")

	b.time = b.time.Add(emergencyIdle - time.Second)
	if text := body(t, b.get("/")); !strings.Contains(text, "(admin)") {
		t.Errorf("not an admin:\n%s", text)
	}
	mine := maps.Clone(b.cookies)
	b.wantStatus(b.send("POST", "/local-login", form), http.StatusForbidden) // the second time
	b.wantEvent(audit.ResultRefused, "unknown", "not valid")

	b.cookies = mine
	for range 4 {
		b.time = b.time.Add(emergencyIdle - time.Second)
		b.get("/")
	}
	b.wantRedirect(b.get("/"), "/sign-in?next=%2F")
}

// Every route is in one table and enforces the role it names.
func TestEveryRouteChecksARole(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	var open []string
	for _, r := range b.routes() {
		if r.access == public {
			open = append(open, strings.TrimSpace(r.method+" "+r.path))
			continue
		}
		roles, checked := map[access][]config.Role{
			accessAnyRole:  {config.RoleViewer, config.RoleOperator, config.RoleAdmin, config.RoleHelpdesk},
			accessViewer:   {config.RoleViewer, config.RoleOperator, config.RoleAdmin},
			accessOperator: {config.RoleOperator, config.RoleAdmin},
			accessReset:    {config.RoleAdmin, config.RoleHelpdesk},
			accessAdmin:    {config.RoleAdmin},
		}[r.access]
		if !checked {
			t.Errorf("%s %s has no role check that this test knows", r.method, r.path)
		}
		target := strings.NewReplacer("{$}", "", "{id}", "7").Replace(r.path)
		for _, role := range []config.Role{"", config.RoleViewer, config.RoleOperator, config.RoleAdmin, config.RoleHelpdesk} {
			b := newSite(t, config.SignInGoogle)
			b.roles = map[config.Role][]string{"boss": {"x"}, config.RoleViewer: {"tech@example.org"}}
			b.signIn()
			b.roles = map[config.Role][]string{role: {"tech@example.org"}}
			if role == config.RoleHelpdesk {
				b.roles, b.helpDesk = nil, []config.HelpDesk{{Member: "tech@example.org", Schools: []string{"100"}}}
			}
			res := b.send(r.method, target, url.Values{})
			allowed := res.StatusCode != http.StatusForbidden && !strings.HasPrefix(res.Header.Get("Location"), "/sign-in")
			if allowed != slices.Contains(roles, role) {
				t.Errorf("%s %s as %q: status %d", r.method, r.path, role, res.StatusCode)
			}
		}
	}
	want := []string{"GET /sign-in", "GET /auth/start", "GET /auth/callback", "POST /sign-out",
		"GET /local-login", "POST /local-login", "GET /healthz", "GET /static/style.css", "GET /static/htmx.min.js", "/"}
	if !slices.Equal(open, want) {
		t.Errorf("these pages need no sign-in: %q\nwant %q", open, want)
	}
	for _, bad := range []access{"", "everyone", access(config.RoleHelpdesk)} {
		if _, err := b.mux([]route{{"GET", "/x", bad, b.home}}); err == nil {
			t.Errorf("a route with access %q was accepted", bad)
		}
	}

	// Nothing registers a handler outside the table.
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, file := range files {
		if strings.HasSuffix(file.Name(), ".go") && !strings.HasSuffix(file.Name(), "_test.go") {
			text, err := os.ReadFile(file.Name())
			if err != nil {
				t.Fatal(err)
			}
			found += len(regexp.MustCompile(`\.Handle(Func)?\(`).FindAll(text, -1))
		}
	}
	if found != 1 {
		t.Errorf("handlers are registered in %d places, want only Server.mux", found)
	}
}

func TestBrokenSettingsLetNobodyIn(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	b.signIn()
	b.rolesOK = errors.New("line 3")
	b.wantStatus(b.get("/"), http.StatusServiceUnavailable)
	b.wantStatus(b.signIn(), http.StatusServiceUnavailable)
	b.rolesOK = nil
	b.wantStatus(b.get("/"), http.StatusOK)
}

func TestRequestsFromOtherSites(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	b.signIn()
	for name, headers := range map[string][2]string{ // Origin, Sec-Fetch-Site
		"another site":       {"https://evil.example", "cross-site"},
		"a neighbor":         {"https://other.example.org", "same-site"},
		"another port":       {base + ":8443", ""},
		"plain HTTP":         {"http://enrollwright.example.org", ""},
		"hidden":             {"null", ""},
		"nothing":            {"", ""},
		"typed":              {"", "none"},
		"only a good Origin": {base, "cross-site"},
	} {
		res := b.send("POST", "/sign-out", nil, func(r *http.Request) {
			r.Header.Set("Origin", headers[0])
			r.Header.Set("Sec-Fetch-Site", headers[1])
		})
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("%s: status %d", name, res.StatusCode)
		}
	}
	b.wantStatus(b.get("/"), http.StatusOK) // still signed in
	b.wantRedirect(b.send("POST", "/sign-out", nil, func(r *http.Request) { r.Header.Del("Sec-Fetch-Site") }), "/sign-in")

	for host, status := range map[string]int{
		"enrollwright.example.org": 200, "Enrollwright.example.org:443": 200,
		"evil.example": 421, "enrollwright.example.org:80": 421, "enrollwright.example.org.": 421, "": 421,
	} {
		b.wantStatus(b.send("GET", "/sign-in", nil, func(r *http.Request) { r.Host = host }), status)
	}
}

// A monitoring tool asks without signing in, by any name or address of the server.
func TestHealth(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	healthy := true
	b.Healthy = func() bool { return healthy }
	for _, tt := range []struct {
		healthy bool
		status  int
		body    string
	}{{true, 200, `{"status":"ok"}`}, {false, 503, `{"status":"failing"}`}} {
		healthy = tt.healthy
		for _, host := range []string{"enrollwright.example.org", "10.0.0.5:8443", ""} {
			for _, method := range []string{"GET", "HEAD"} {
				res := b.send(method, "/healthz", nil, func(r *http.Request) { r.Host = host })
				b.wantStatus(res, tt.status)
				if got := strings.TrimSpace(body(t, res)); got != tt.body {
					t.Errorf("got %q, want only %q", got, tt.body)
				}
				if res.Header.Get("Cache-Control") != "no-store" || len(res.Cookies()) != 0 {
					t.Errorf("the headers are %v", res.Header)
				}
			}
		}
	}
	b.wantStatus(b.send("POST", "/healthz", nil), http.StatusNotFound)
	b.wantStatus(b.send("GET", "/healthz/../plans", nil, func(r *http.Request) { r.Host = "evil.example" }), http.StatusMisdirectedRequest)
	if len(b.events) != 0 {
		t.Errorf("recorded %v", b.events)
	}
}

func TestNextStaysHere(t *testing.T) {
	for next, want := range map[string]string{
		"/plans/3?a=b": "/plans/3?a=b", "": "/", "plans": "/", "//evil.example": "/", `/\evil.example`: "/",
		"https://evil.example/": "/", "/\t/evil.example": "/", "javascript:alert(1)": "/", "/" + strings.Repeat("a", 2000): "/",
	} {
		if got := localPath(next); got != want {
			t.Errorf("localPath(%q) = %q, want %q", next, got, want)
		}
	}
}

// Every kind of page loads nothing from elsewhere and links to the source.
func TestPages(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	b.signIn()
	answers := map[string]*http.Response{
		"home":        b.get("/"),
		"plan":        b.get("/plans/7"),
		"audit log":   b.get("/audit"),
		"sign-in":     b.get("/sign-in"),
		"local login": b.get("/local-login?token=%22%3E%3Cscript%3E"),
		"not found":   b.get("/nothing"),
		"used link":   b.send("POST", "/local-login", nil),
		"wrong host":  b.send("GET", "/", nil, func(r *http.Request) { r.Host = "x" }),
		"other site":  b.send("POST", "/", nil, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }),
		"callback":    b.get("/auth/callback"),
	}
	loads := regexp.MustCompile(`(?i)<(?:script(?: src="([^"]*)" defer>)?|img|iframe|object|embed|video|audio|source|base|meta http-equiv)|<link[^>]*href="([^"]*)"|\s(?:src|srcset|style|on\w+)=|<form[^>]*action="([^"]*)"`)
	for name, res := range answers {
		text := body(t, res)
		if !strings.Contains(text, `<a href="`+source+`"`) {
			t.Errorf("%s has no link to the source:\n%s", name, text)
		}
		for _, m := range loads.FindAllStringSubmatch(text, -1) {
			if address := m[1] + m[2] + m[3]; !strings.HasPrefix(address, "/") || strings.HasPrefix(address, "//") {
				t.Errorf("%s has %s", name, m[0])
			}
		}
		policy := res.Header.Get("Content-Security-Policy")
		if !strings.HasPrefix(policy, "default-src 'none'; ") || strings.Contains(policy, "http") ||
			strings.Contains(policy, "*") || strings.Contains(policy, "unsafe") {
			t.Errorf("%s: policy %q", name, policy)
		}
		for _, part := range []string{"script-src 'self';", "connect-src 'self';", "form-action 'self'", "frame-ancestors 'none'", "base-uri 'none'"} {
			if !strings.Contains(policy, part) {
				t.Errorf("%s: policy %q, want %s", name, policy, part)
			}
		}
		for header, want := range map[string]string{
			"Cache-Control": "no-store", "X-Content-Type-Options": "nosniff", "Strict-Transport-Security": "max-age=604800",
		} {
			if got := res.Header.Get(header); got != want {
				t.Errorf("%s: %s is %q, want %q", name, header, got, want)
			}
		}
	}
	if css := body(t, b.get("/static/style.css")); css == "" || strings.Contains(css, "url(") || strings.Contains(css, "@import") {
		t.Error("the style sheet is missing or loads something")
	}
	for _, bad := range []string{"", "javascript:alert(1)", "abc123"} {
		if _, err := New(Options{Settings: b.Settings, SourceURL: bad}); err == nil {
			t.Errorf("source link %q was accepted", bad)
		}
	}
}

// A flood of failures must not fill the log, which is never cleaned up.
func TestFailuresAreLimited(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	for range failureLimit + 50 {
		b.get("/auth/callback")
	}
	if len(b.events) != failureLimit {
		t.Errorf("%d events, want %d", len(b.events), failureLimit)
	}
	b.wantEvent(audit.ResultRefused, "unknown", "too many")
	// Other kinds are still recorded.
	b.send("POST", "/local-login", nil)
	b.wantEvent(audit.ResultRefused, "unknown", "emergency link")
	b.idp.claims["email"] = "student@example.org"
	b.signIn()
	b.wantEvent(audit.ResultRefused, "unknown", "no role")
	b.idp.claims["email"] = "tech@example.org"
	b.signIn()
	b.wantEvent(audit.ResultOK, "tech@example.org", "signed in")
	b.time = b.time.Add(failureWindow)
	b.get("/auth/callback")
	b.wantEvent(audit.ResultFailed, "unknown", "did not start")
}
