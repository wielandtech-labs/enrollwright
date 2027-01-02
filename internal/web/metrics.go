// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/metrics"
)

const (
	metricsPath = "/metrics"
	// MetricsTokenName is the credential that a monitoring tool has to send.
	MetricsTokenName = "metrics-token"

	minMetricsToken = 32
)

// CheckMetricsToken refuses a token that could be guessed or can't be sent in a header.
// The error doesn't repeat it.
func CheckMetricsToken(token core.Secret) error {
	text := token.Reveal()
	if len(text) < minMetricsToken {
		return fmt.Errorf("%s needs at least %d characters", MetricsTokenName, minMetricsToken)
	}
	if strings.ContainsFunc(text, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return fmt.Errorf("%s may have only ASCII letters, digits and signs, without spaces", MetricsTokenName)
	}
	return nil
}

// hasToken reports whether a request may read the metrics. A refusal is not recorded,
// because anyone who can reach the dashboard could fill the audit log with them.
func (s *Server) hasToken(r *http.Request) bool {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	// Hashes have the same length, so the time it takes says nothing about the token.
	got, want := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(s.MetricsToken.Reveal()))
	return strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request, _ visitor) {
	text, err := s.Metrics(r.Context())
	if err != nil {
		// The error can name a path, and the page is asked for all the time, so it isn't
		// logged either. "enrollwright doctor" says what is wrong with the database.
		http.Error(w, "The metrics can't be read now.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", metrics.ContentType)
	_, _ = w.Write(text) // the tool may be gone
}
