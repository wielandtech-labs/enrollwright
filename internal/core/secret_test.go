// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const testPassword = "hunter2"

// checkHidden fails if out has the password, plain or as hex.
func checkHidden(t *testing.T, how, out string) {
	t.Helper()
	lower := strings.ToLower(out)
	if strings.Contains(lower, testPassword) || strings.Contains(lower, fmt.Sprintf("%x", testPassword)) {
		t.Errorf("%s leaks the password: %s", how, out)
	}
}

func TestSecretFormat(t *testing.T) {
	s := NewSecret(testPassword)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%t"} {
		for _, value := range []any{s, &s} {
			if got := fmt.Sprintf(verb, value); got != redacted {
				t.Errorf("%s of %T = %q, want %q", verb, value, got, redacted)
			}
		}
		for _, value := range []any{
			Change{Password: s},
			&Change{Password: s},
			[]Secret{s},
			map[string]Secret{"password": s},
			struct{ private Secret }{s},
			struct{ private *Secret }{&s},
			struct{ private []Secret }{[]Secret{s}},
		} {
			checkHidden(t, fmt.Sprintf("%s of %T", verb, value), fmt.Sprintf(verb, value))
		}
	}
	if got := s.String(); got != redacted {
		t.Errorf("String() = %q", got)
	}
	checkHidden(t, "an error", fmt.Errorf("failed: %v", s).Error())
}

func TestSecretJSON(t *testing.T) {
	s := NewSecret(testPassword)
	data, err := json.Marshal(s)
	if err != nil || string(data) != `"[redacted]"` {
		t.Errorf("Marshal = %s, %v", data, err)
	}
	for _, value := range []any{&s, Change{Password: s}, map[string]any{"p": s}} {
		data, err := json.Marshal(value)
		if err != nil || !strings.Contains(string(data), redacted) {
			t.Errorf("Marshal(%T) = %s, %v", value, data, err)
		}
		checkHidden(t, "json", string(data))
	}
	if err := json.Unmarshal([]byte(`"[redacted]"`), &s); err == nil {
		t.Error("a redacted secret was read back as a password")
	}
}

func TestSecretSlog(t *testing.T) {
	s := NewSecret(testPassword)
	var buf bytes.Buffer
	for _, h := range []slog.Handler{slog.NewTextHandler(&buf, nil), slog.NewJSONHandler(&buf, nil)} {
		for _, value := range []any{s, &s, Change{Password: s}, []Secret{s}, struct{ private Secret }{s}} {
			buf.Reset()
			slog.New(h).With("with", value).Info("test", "value", value, slog.Group("g", "value", value))
			if buf.Len() == 0 {
				t.Fatal("nothing was logged")
			}
			checkHidden(t, fmt.Sprintf("%T of %T", h, value), buf.String())
		}
		buf.Reset()
		slog.New(h).Info("test", "value", s)
		if !strings.Contains(buf.String(), redacted) {
			t.Errorf("%T: %s", h, buf.String())
		}
	}
}

func TestSecretReveal(t *testing.T) {
	if s := NewSecret(testPassword); s.Reveal() != testPassword || s.IsZero() {
		t.Error("the password was not kept")
	}
	var zero Secret
	if zero.Reveal() != "" || !zero.IsZero() || !NewSecret("").IsZero() {
		t.Error("an empty secret is not zero")
	}
	if got := fmt.Sprint(zero); got != redacted {
		t.Errorf("empty secret prints %q", got)
	}
}
