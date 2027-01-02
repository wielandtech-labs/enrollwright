// SPDX-License-Identifier: AGPL-3.0-or-later

// Package webhook sends alerts as JSON over HTTPS. They are signed as
// https://www.standardwebhooks.com says.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/alert"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const timeout = 30 * time.Second

// Sender sends messages to one address.
type Sender struct {
	URL   string // https
	key   []byte
	Roots *x509.CertPool // nil for those of the system
}

var _ alert.Sender = (*Sender)(nil)

// New reads the signing key: 24 to 64 bytes in base64, with or without "whsec_" in
// front of it.
func New(address string, secret core.Secret) (*Sender, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(secret.Reveal()), "whsec_"))
	if err != nil || len(key) < 24 || len(key) > 64 {
		return nil, errors.New("the key must be 24 to 64 random bytes in base64, such as from \"openssl rand -base64 32\"")
	}
	return &Sender{URL: address, key: key}, nil
}

type payload struct {
	Type      string        `json:"type"`
	Timestamp string        `json:"timestamp"`
	Data      alert.Message `json:"data"`
}

// Send posts the message. Only an answer from 200 to 299 counts as delivered.
func (s *Sender) Send(ctx context.Context, m alert.Message) error {
	body, err := json.Marshal(payload{"enrollwright.alert", m.At.UTC().Format(time.RFC3339), m})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var written atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) { written.Store(info.Err == nil) },
	})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, bytes.NewReader(body))
	if err != nil {
		return errors.New("alerts.webhook is not an address")
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "Enrollwright")
	request.Header.Set("webhook-id", m.ID)
	request.Header.Set("webhook-timestamp", now)
	request.Header.Set("webhook-signature", s.sign(m.ID, now, body))

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: s.Roots, MinVersion: tls.VersionTLS12}
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		// The whole error has the address, which can hold a key.
		if whole, ok := errors.AsType[*url.Error](err); ok {
			err = whole.Err
		}
		if written.Load() {
			return &alert.Unsure{Err: fmt.Errorf("the webhook did not answer: %w", err)}
		}
		return fmt.Errorf("connect to the webhook: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	switch {
	case response.StatusCode >= 200 && response.StatusCode < 300:
		return nil
	case response.StatusCode >= 300 && response.StatusCode < 400:
		return fmt.Errorf("the webhook sends Enrollwright to another address (status %d). Put that address in alerts.webhook", response.StatusCode)
	}
	return fmt.Errorf("the webhook answered with status %d", response.StatusCode)
}

func (s *Sender) sign(id, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, s.key)
	_, _ = fmt.Fprintf(mac, "%s.%s.%s", id, timestamp, body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}
