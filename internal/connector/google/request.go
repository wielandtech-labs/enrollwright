// SPDX-License-Identifier: AGPL-3.0-or-later

package google

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/time/rate"
	"google.golang.org/api/googleapi"

	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// apiError is an answer from Google that a second try won't change.
type apiError struct {
	Code    int
	Reason  string
	Message string // Google's own, which can contain a name or an address
	Limited bool   // one of its reasons means "not so fast"
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Google answered %d (%s): %s", e.Code, e.Reason, e.Message)
}

// errSignIn means Google didn't accept the service account's key.
var errSignIn = errors.New("the sign-in of the service account was refused by Google. Check that the key still exists and that the server's clock is right")

// rateLimitReasons are the reasons with which a 403 means "not so fast". Any other
// 403 is about permissions.
var rateLimitReasons = []string{"userRateLimitExceeded", "rateLimitExceeded", "quotaExceeded"}

// convert turns an error of Google's client into one of ours. It never holds the
// request.
func convert(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if refused, ok := errors.AsType[*oauth2.RetrieveError](err); ok {
		if refused.Response != nil && refused.Response.StatusCode < 500 && refused.Response.StatusCode != http.StatusTooManyRequests {
			return errSignIn
		}
		return &core.RetryableError{Err: errors.New("the sign-in service of Google is not available")}
	}
	answer, ok := errors.AsType[*googleapi.Error](err)
	if !ok {
		return &core.RetryableError{Err: fmt.Errorf("no answer from Google: %w", err)}
	}
	e := &apiError{Code: answer.Code, Reason: "no reason", Message: answer.Message}
	for i, item := range answer.Errors {
		if i == 0 && item.Reason != "" {
			e.Reason = item.Reason
		}
		e.Limited = e.Limited || slices.Contains(rateLimitReasons, item.Reason)
	}
	switch {
	case e.Code == http.StatusTooManyRequests, e.Code >= 500,
		e.Code == http.StatusForbidden && e.Limited,
		// Google documents this one for changes right after a create.
		strings.Contains(strings.ToLower(e.Message), "user creation is not complete"):
		return &core.RetryableError{Err: e, After: retryAfter(answer.Header)}
	}
	return e
}

func retryAfter(header http.Header) time.Duration {
	text := header.Get("Retry-After")
	if seconds, err := strconv.Atoi(text); err == nil {
		return max(0, time.Duration(seconds)*time.Second)
	}
	if at, err := http.ParseTime(text); err == nil {
		return max(0, time.Until(at))
	}
	return 0
}

func hasCode(err error, codes ...int) bool {
	e, ok := errors.AsType[*apiError](err)
	return ok && slices.Contains(codes, e.Code)
}

// accountError is for a request about one account.
func accountError(err error) error {
	if hasCode(err, http.StatusNotFound) {
		return core.ErrNotFound
	}
	return err
}

func wait(ctx context.Context, limiter *rate.Limiter) error {
	err := limiter.Wait(ctx)
	if err != nil && ctx.Err() == nil {
		return context.DeadlineExceeded // it would pass during the wait
	}
	return err
}

// call sends one request, once.
func call[T any](ctx context.Context, r *Reader, send func() (T, error)) (T, error) {
	if err := wait(ctx, r.requests); err != nil {
		var none T
		return none, err
	}
	v, err := send()
	err = convert(err)
	if r.options.Count != nil {
		r.options.Count(answerOf(err))
	}
	return v, err
}

// answerOf takes an error from convert.
func answerOf(err error) connector.Answer {
	e, ok := errors.AsType[*apiError](err)
	switch {
	case err == nil, ok && e.Code == http.StatusNotFound:
		return connector.AnswerOK
	case ok && (e.Code == http.StatusTooManyRequests || e.Code == http.StatusForbidden && e.Limited):
		return connector.AnswerThrottled
	}
	return connector.AnswerFailed
}

// read is call with retries. A list takes thousands of requests, and one that
// fails must not mean starting again.
func read[T any](ctx context.Context, r *Reader, send func() (T, error)) (T, error) {
	for try := 1; ; try++ {
		v, err := call(ctx, r, send)
		again, ok := errors.AsType[*core.RetryableError](err)
		if !ok || try == readTries || again.After > time.Minute {
			return v, err
		}
		pause := time.Second << (try - 1)
		timer := time.NewTimer(max(pause/2+rand.N(pause/2), again.After))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return v, ctx.Err()
		}
	}
}

// pages calls get with the token of each page until there are no more.
func pages(ctx context.Context, r *Reader, get func(token string) (next string, err error)) error {
	for token := ""; ; {
		next, err := read(ctx, r, func() (string, error) { return get(token) })
		if err != nil {
			return err
		}
		if next == "" {
			return nil
		}
		if next == token {
			return errors.New("the same page came back from Google twice")
		}
		token = next
	}
}
