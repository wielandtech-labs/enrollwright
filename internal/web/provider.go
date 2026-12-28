// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"crypto/subtle"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/wielandtech-labs/enrollwright/internal/config"
)

const (
	providerTimeout = 10 * time.Second
	providerRetry   = 10 * time.Second // after the provider could not be reached
)

// identity is a person as the provider knows them.
type identity struct {
	id   string // never changes and is never reused
	name string // for people to read, never to decide anything
	// The settings give roles by one of these.
	email  string   // Google only, in lowercase
	groups []string // Microsoft only
}

func (i identity) isMember(member string) bool {
	return member != "" && (member == i.email || slices.Contains(i.groups, member))
}

// signInError is a sign-in that the provider or this server refused. The reason
// goes in the audit log, so it is always one of a few fixed texts, with at most
// the provider's ID for the person.
type signInError struct {
	reason string
	// needsPerson means that the provider only wants to ask the person something.
	needsPerson bool
}

func (e *signInError) Error() string { return e.reason }

func refused(reason string) error { return &signInError{reason: reason} }

// errUnreachable means the provider could not be asked.
var errUnreachable = errors.New("the sign-in provider can't be reached")

// provider signs people in with OpenID Connect.
type provider struct {
	settings config.DashboardServer
	Label    string
	issuer   string
	extra    []oauth2.AuthCodeOption
	oauth    oauth2.Config
	client   *http.Client
	now      func() time.Time
	log      *log.Logger
	// exchanges limits how many codes are checked at once. Strangers can send
	// made-up ones, and the provider could then slow down the whole app.
	exchanges chan struct{}

	mu       sync.Mutex
	verifier *oidc.IDTokenVerifier // nil until the provider was reached
	failed   time.Time
	failure  error
}

func newProvider(o Options) (*provider, error) {
	p := &provider{
		settings: o.Settings,
		client:   &http.Client{Timeout: providerTimeout},
		now:      o.Now,
		log:      o.Log,

		exchanges: make(chan struct{}, 4),
		oauth: oauth2.Config{
			ClientID: o.Settings.ClientID, ClientSecret: o.ClientSecret.Reveal(),
			RedirectURL: o.Settings.URL + "/auth/callback",
			Scopes:      []string{oidc.ScopeOpenID, "profile"},
		},
	}
	switch o.Settings.SignIn {
	case config.SignInMicrosoft:
		p.Label = "Microsoft"
		p.issuer = "https://login.microsoftonline.com/" + o.Settings.Tenant + "/v2.0"
	case config.SignInGoogle:
		p.Label = "Google"
		p.issuer = "https://accounts.google.com"
		p.oauth.Scopes = append(p.oauth.Scopes, "email")
		// This only picks the right account on Google's page. check decides.
		p.extra = append(p.extra, oauth2.SetAuthURLParam("hd", o.Settings.Domain))
	default:
		return nil, errors.New("unknown sign-in provider")
	}
	return p, nil
}

// connect reads the provider's addresses and keys the first time it is needed.
func (p *provider) connect() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.verifier != nil {
		return nil
	}
	if p.failure != nil && p.now().Sub(p.failed) < providerRetry {
		return p.failure
	}
	// The provider keeps this context for fetching new keys later, so it must
	// not end with a request.
	found, err := oidc.NewProvider(oidc.ClientContext(context.Background(), p.client), p.issuer)
	if err != nil {
		p.failed, p.failure = p.now(), errUnreachable
		p.log.Print(errUnreachable, ": ", err)
		return p.failure
	}
	p.oauth.Endpoint = found.Endpoint()
	p.oauth.Endpoint.AuthStyle = oauth2.AuthStyleInParams
	p.verifier = found.Verifier(&oidc.Config{
		ClientID: p.settings.ClientID, SupportedSigningAlgs: []string{oidc.RS256}, Now: p.now,
	})
	return nil
}

// startURL returns the provider's page for a flow. Hint is who is expected to
// confirm a session, for a silent flow.
func (p *provider) startURL(f flow, hint string) (string, error) {
	if err := p.connect(); err != nil {
		return "", err
	}
	options := append([]oauth2.AuthCodeOption{oidc.Nonce(f.Nonce), oauth2.S256ChallengeOption(f.Verifier)}, p.extra...)
	if f.Silent {
		options = append(options, oauth2.SetAuthURLParam("prompt", "none"), oauth2.SetAuthURLParam("login_hint", hint))
	} else {
		options = append(options, oauth2.SetAuthURLParam("prompt", "select_account"))
	}
	return p.oauth.AuthCodeURL(f.State, options...), nil
}

// finish turns the provider's answer into a checked identity.
func (p *provider) finish(ctx context.Context, f flow, code, problem string) (identity, error) {
	switch problem {
	case "":
	case "login_required", "interaction_required", "consent_required", "account_selection_required":
		return identity{}, &signInError{reason: "the provider needs to ask the person something", needsPerson: true}
	case "access_denied":
		return identity{}, refused("the person or the provider canceled the sign-in")
	default:
		// The text comes from the browser, so it isn't repeated.
		return identity{}, refused("the provider reported an error")
	}
	if code == "" {
		return identity{}, refused("the provider sent no code")
	}
	if err := p.connect(); err != nil {
		return identity{}, err
	}
	select {
	case p.exchanges <- struct{}{}:
		defer func() { <-p.exchanges }()
	case <-ctx.Done():
		return identity{}, errUnreachable
	}
	ctx = oidc.ClientContext(ctx, p.client)
	token, err := p.oauth.Exchange(ctx, code, oauth2.VerifierOption(f.Verifier))
	if err != nil {
		// The error can hold the provider's whole answer, so only the short code
		// from the standard is kept.
		if answer, ok := errors.AsType[*oauth2.RetrieveError](err); ok {
			switch answer.ErrorCode {
			case "invalid_client", "unauthorized_client":
				return identity{}, refused("the provider did not accept the client secret")
			case "invalid_grant":
				return identity{}, refused("the provider did not accept the code")
			}
			return identity{}, refused("the provider reported an error")
		}
		return identity{}, errUnreachable
	}
	raw, _ := token.Extra("id_token").(string)
	if raw == "" {
		return identity{}, refused("the provider sent no ID token")
	}
	return p.check(ctx, raw, f.Nonce)
}

// check accepts an ID token only if the provider signed it for this server and
// this sign-in, and it belongs to the district.
func (p *provider) check(ctx context.Context, raw, nonce string) (identity, error) {
	token, err := p.verifier.Verify(ctx, raw)
	if err != nil {
		return identity{}, refused("the ID token is not valid")
	}
	if !sameText(token.Nonce, nonce) {
		return identity{}, refused("the ID token is for another sign-in")
	}
	var claims struct {
		// Microsoft
		Tenant     string         `json:"tid"`
		ObjectID   string         `json:"oid"`
		Username   string         `json:"preferred_username"`
		Groups     []string       `json:"groups"`
		HasGroups  any            `json:"hasgroups"`
		ClaimNames map[string]any `json:"_claim_names"`
		// Google
		Domain        string `json:"hd"`
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
	}
	if err := token.Claims(&claims); err != nil {
		return identity{}, refused("the ID token is not valid")
	}

	if p.settings.SignIn == config.SignInGoogle {
		if p.settings.Domain == "" || !strings.EqualFold(claims.Domain, p.settings.Domain) {
			return identity{}, refused("the account is not in the district's domain")
		}
		if !claims.EmailVerified || claims.Email == "" || token.Subject == "" {
			return identity{}, refused("the account has no verified email address")
		}
		return identity{
			id: "Google " + token.Subject, name: claims.Email, email: strings.ToLower(claims.Email),
		}, nil
	}

	if p.settings.Tenant == "" || !strings.EqualFold(claims.Tenant, p.settings.Tenant) {
		return identity{}, refused("the account is not in the district's tenant")
	}
	if claims.ObjectID == "" {
		return identity{}, refused("the ID token does not say who signed in")
	}
	who := identity{id: "Microsoft " + strings.ToLower(claims.ObjectID), name: claims.Username}
	if who.name == "" {
		who.name = who.id
	}
	for _, group := range claims.Groups {
		who.groups = append(who.groups, strings.ToLower(group))
	}
	// Microsoft leaves the list out if it is too long.
	if _, left := claims.ClaimNames["groups"]; who.groups == nil && (left || claims.HasGroups != nil) {
		return identity{}, refused("the person is in too many groups for Microsoft to list. " +
			"Set the app to send only the groups assigned to it")
	}
	return who, nil
}

func sameText(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
