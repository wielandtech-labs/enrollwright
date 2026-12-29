// SPDX-License-Identifier: AGPL-3.0-or-later

package entra

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const loginHost = "https://login.microsoftonline.com"

// signer gets access tokens with a certificate.
type signer struct {
	http     *http.Client
	now      func() time.Time
	endpoint string
	clientID string
	key      *rsa.PrivateKey
	expires  time.Time // of the certificate
	thumb    string

	mu    sync.Mutex
	token string
	until time.Time
}

// parseCertificate reads a certificate and its private key from PEM text. Errors
// never repeat any of it.
func parseCertificate(text core.Secret) (*x509.Certificate, *rsa.PrivateKey, error) {
	var certs []*x509.Certificate
	var key *rsa.PrivateKey
	for rest := []byte(text.Reveal()); ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		switch block.Type {
		case "CERTIFICATE":
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return nil, nil, errors.New("the certificate is damaged")
			}
			certs = append(certs, cert)
		case "PRIVATE KEY", "RSA PRIVATE KEY":
			parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
			if err != nil {
				parsed, err = x509.ParsePKCS1PrivateKey(block.Bytes)
			}
			rsaKey, ok := parsed.(*rsa.PrivateKey)
			if err != nil || !ok {
				return nil, nil, errors.New("the private key is damaged or is not an RSA key")
			}
			key = rsaKey
		case "ENCRYPTED PRIVATE KEY":
			return nil, nil, errors.New("the private key has a password; store it without one")
		}
	}
	if len(certs) == 0 || key == nil {
		return nil, nil, errors.New("it must hold a certificate and its private key, both as PEM text")
	}
	for _, cert := range certs {
		if key.PublicKey.Equal(cert.PublicKey) {
			return cert, key, nil
		}
	}
	return nil, nil, errors.New("the private key does not belong to the certificate")
}

// get returns a token that is valid for a while. Fresh asks for a new one,
// because Graph refused the last.
func (s *signer) get(ctx context.Context, refused string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && s.token != refused && s.now().Before(s.until) {
		return s.token, nil
	}
	if !s.now().Before(s.expires) {
		return "", fmt.Errorf("the certificate for Entra expired on %s; add a new one to the app and store it as %s",
			s.expires.UTC().Format(time.DateOnly), SecretName)
	}
	assertion, err := s.assertion()
	if err != nil {
		return "", err
	}
	form := url.Values{
		"client_id": {s.clientID}, "scope": {graphHost + "/.default"}, "grant_type": {"client_credentials"},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"}, "client_assertion": {assertion},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		return "", networkError(ctx, "sign in to Entra", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", networkError(ctx, "sign in to Entra", err)
	}
	var answer struct {
		Token   string `json:"access_token"`
		Seconds int    `json:"expires_in"`
		Error   string `json:"error"`
		Text    string `json:"error_description"`
	}
	jsonErr := json.Unmarshal(data, &answer)
	if resp.StatusCode != http.StatusOK {
		err := signInError(resp.StatusCode, answer.Error, answer.Text)
		if isTemporary(resp.StatusCode) {
			return "", &core.RetryableError{Err: err, After: retryAfter(resp.Header.Get("Retry-After"), s.now())}
		}
		return "", err
	}
	if jsonErr != nil || answer.Token == "" {
		return "", errors.New("sign in to Entra: the answer has no token")
	}
	s.token = answer.Token
	// Renew early, so that a token never runs out on the way.
	s.until = s.now().Add(time.Duration(answer.Seconds)*time.Second - 5*time.Minute)
	return s.token, nil
}

// assertion proves that Enrollwright has the certificate's private key. See
// https://learn.microsoft.com/en-us/entra/identity-platform/certificate-credentials
func (s *signer) assertion() (string, error) {
	now := s.now().Unix()
	part := func(v map[string]any) string {
		data, _ := json.Marshal(v) // text and numbers always work
		return base64.RawURLEncoding.EncodeToString(data)
	}
	text := part(map[string]any{"alg": "PS256", "typ": "JWT", "x5t#S256": s.thumb}) + "." + part(map[string]any{
		"aud": s.endpoint, "iss": s.clientID, "sub": s.clientID, "jti": rand.Text(), "iat": now, "nbf": now, "exp": now + 300,
	})
	sum := sha256.Sum256([]byte(text))
	signature, err := rsa.SignPSS(rand.Reader, s.key, crypto.SHA256, sum[:], &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
	if err != nil {
		return "", fmt.Errorf("sign in to Entra: %w", err)
	}
	return text + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

var signInCode = regexp.MustCompile(`AADSTS\d+`)

// signInError leaves out Microsoft's own text, apart from its code.
func signInError(status int, name, text string) error {
	code := signInCode.FindString(text)
	hint := ""
	switch code {
	case "AADSTS90002":
		hint = ": entra.tenant is not a tenant"
	case "AADSTS700016":
		hint = ": the tenant has no app with the ID in entra.client_id"
	case "AADSTS700027":
		hint = ": the stored certificate is not one of the app's certificates"
	case "":
		code = strings.Trim(fmt.Sprintf("%.60q", name), `"`)
	}
	return fmt.Errorf("sign in to Entra: Microsoft refused with %d %s%s", status, code, hint)
}
