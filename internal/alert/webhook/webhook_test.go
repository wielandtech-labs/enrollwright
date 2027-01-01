// SPDX-License-Identifier: AGPL-3.0-or-later

package webhook

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/alert"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const key = "MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"

func message() alert.Message {
	return alert.Writer{Zone: time.UTC}.Write(time.Date(2027, 3, 8, 12, 0, 0, 0, time.UTC), alert.Due{New: []alert.Problem{{Kind: alert.PlanWaits, Plan: 7, Changes: 1234}}}, nil)
}

func send(t *testing.T, ctx context.Context, answer http.HandlerFunc) error {
	t.Helper()
	server := httptest.NewTLSServer(answer)
	defer server.Close()
	s, err := New(server.URL+"/hooks/hidden-key", core.NewSecret("whsec_"+key))
	if err != nil {
		t.Fatal(err)
	}
	s.Roots = x509.NewCertPool()
	s.Roots.AddCert(server.Certificate())
	err = s.Send(ctx, message())
	if err != nil && strings.Contains(err.Error(), "hidden-key") {
		t.Errorf("the error has the address: %v", err)
	}
	return err
}

// The example in the specification of Standard Webhooks.
func TestSignature(t *testing.T) {
	s, err := New("https://example.org", core.NewSecret("whsec_"+key+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.sign("msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", []byte(`{"test": 2432232314}`)), "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	for _, bad := range []string{"", "secret", "c2hvcnQ=", strings.Repeat("QUFB", 30)} {
		if _, err := New("https://example.org", core.NewSecret(bad)); err == nil || bad != "" && strings.Contains(err.Error(), bad) {
			t.Errorf("the key %q: %v", bad, err)
		}
	}
}

func TestSend(t *testing.T) {
	m := message()
	err := send(t, t.Context(), func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s, _ := New("", core.NewSecret(key))
		id, at := r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp")
		if r.Method != http.MethodPost || id != m.ID || r.Header.Get("webhook-signature") != s.sign(id, at, body) {
			t.Errorf("got %s with %v", r.Method, r.Header)
		}
		var got struct {
			Type, Timestamp string
			Data            alert.Message
		}
		if err := json.Unmarshal(body, &got); err != nil || got.Type != "enrollwright.alert" || got.Data.Title != m.Title || len(got.Data.Items) != 1 || got.Data.Items[0] != m.Items[0] {
			t.Errorf("got %s, %v", body, err)
		}
		w.WriteHeader(http.StatusAccepted)
	})
	if err != nil {
		t.Error(err)
	}
}

func TestFailures(t *testing.T) {
	for status, want := range map[int]string{500: "status 500", 404: "status 404", 302: "another address"} {
		requests := 0
		err := send(t, t.Context(), func(w http.ResponseWriter, _ *http.Request) {
			requests++
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(status)
		})
		if err == nil || !strings.Contains(err.Error(), want) || requests != 1 {
			t.Errorf("status %d: %v after %d requests", status, err, requests)
		}
	}

	// It may have arrived, so it is not sent again.
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err := send(t, ctx, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	})
	if _, unsure := errors.AsType[*alert.Unsure](err); !unsure {
		t.Errorf("without an answer: %v", err)
	}

	server := httptest.NewTLSServer(nil)
	defer server.Close()
	s, _ := New(server.URL+"/hidden-key", core.NewSecret(key))
	err = s.Send(t.Context(), message())
	if _, unsure := errors.AsType[*alert.Unsure](err); err == nil || unsure || strings.Contains(err.Error(), "hidden-key") {
		t.Errorf("with a certificate that isn't trusted: %v", err)
	}
}
