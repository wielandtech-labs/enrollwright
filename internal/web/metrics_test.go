// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/metrics"
)

const testToken = "made-up-token-of-32-characters-or-more" // #nosec G101 -- made up

// withMetrics is a dashboard that serves text, or fails.
func withMetrics(t *testing.T, text string, fail *error) *site {
	t.Helper()
	b := newSite(t, config.SignInGoogle)
	options := b.Options
	options.MetricsToken = core.NewSecret(testToken)
	options.Metrics = func(context.Context) ([]byte, error) { return []byte(text), *fail }
	var err error
	if b.Server, err = New(options); err != nil {
		t.Fatal(err)
	}
	b.provider.issuer = b.idp.URL
	return b
}

func TestMetricsNeedTheToken(t *testing.T) {
	var fail error
	b := withMetrics(t, "numbers 1\n", &fail)
	ask := func(method, path, authorization string) *http.Response {
		t.Helper()
		return b.send(method, path, nil, func(r *http.Request) {
			if authorization != "" {
				r.Header.Set("Authorization", authorization)
			}
		})
	}
	refused := func(when string) {
		t.Helper()
		for _, authorization := range []string{
			"", "Bearer", "Bearer ", "Bearer wrong", "Bearer " + testToken + "x", "Bearer " + testToken[1:], "Bearer  " + testToken,
			"Basic " + testToken, testToken,
		} {
			res := ask("GET", "/metrics?token="+testToken, authorization)
			if text := body(t, res); res.StatusCode != http.StatusUnauthorized || strings.Contains(text, "numbers") || strings.Contains(text, testToken) {
				t.Errorf("%s, with %q: status %d, %q", when, authorization, res.StatusCode, text)
			}
			if res.Header.Get("WWW-Authenticate") != "Bearer" || len(res.Cookies()) != 0 {
				t.Errorf("the headers are %v", res.Header)
			}
		}
	}
	refused("signed out")
	b.roles = map[config.Role][]string{config.RoleAdmin: {"tech@example.org"}}
	b.signIn()
	events := len(b.events)
	refused("as an admin")
	if len(b.events) != events || b.log.Len() != 0 {
		t.Errorf("a refusal was recorded: %v, %s", b.events[events:], &b.log)
	}

	for _, scheme := range []string{"Bearer ", "bearer "} {
		res := ask("GET", "/metrics", scheme+testToken)
		if text := body(t, res); res.StatusCode != http.StatusOK || text != "numbers 1\n" || res.Header.Get("Content-Type") != metrics.ContentType ||
			res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("status %d, %q, %v", res.StatusCode, text, res.Header)
		}
	}
	b.wantStatus(ask("POST", "/metrics", "Bearer "+testToken), http.StatusNotFound)
	// The token opens nothing else.
	b.cookies = map[string]string{}
	b.wantRedirect(ask("GET", "/plans", "Bearer "+testToken), "/sign-in?next=%2Fplans")

	fail = errors.New("C:\\secret\\path is gone")
	res := ask("GET", "/metrics", "Bearer "+testToken)
	if text := body(t, res); res.StatusCode != http.StatusServiceUnavailable || strings.Contains(text, "path") || strings.Contains(text, "numbers") {
		t.Errorf("status %d, %q", res.StatusCode, text)
	}
}

func TestNoMetricsWithoutTheSetting(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	b.wantStatus(b.send("GET", "/metrics", nil, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testToken) }), http.StatusNotFound)
	b.wantStatus(b.send("GET", "/metrics", nil, func(r *http.Request) { r.Header.Set("Authorization", "Bearer ") }), http.StatusNotFound)
}

func TestMetricsTokenRules(t *testing.T) {
	for token, good := range map[string]bool{
		testToken: true, strings.Repeat("x", 32): true, strings.Repeat("x", 31): false, "": false,
		strings.Repeat("x", 32) + " y": false, strings.Repeat("x", 32) + "\n": false, strings.Repeat("é", 32): false,
	} {
		err := CheckMetricsToken(core.NewSecret(token))
		if (err == nil) != good || err != nil && token != "" && strings.Contains(err.Error(), token) {
			t.Errorf("%q: %v", token, err)
		}
	}
	b := newSite(t, config.SignInGoogle)
	options := b.Options
	options.Metrics = func(context.Context) ([]byte, error) { return nil, nil }
	if _, err := New(options); err == nil {
		t.Error("a dashboard with metrics and no token was accepted")
	}
}
