// SPDX-License-Identifier: AGPL-3.0-or-later

package entra

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const (
	graphHost = "https://graph.microsoft.com"
	graphRoot = graphHost + "/v1.0"

	batchSize = 20 // the most that Graph takes

	maxReads    = 6
	longestWait = 5 * time.Minute // for one read; a longer one has failed
)

// client makes calls to Graph. It retries reads, which are always safe to
// repeat. The caller retries changes.
type client struct {
	http *http.Client
	auth *signer
	now  func() time.Time
	wait func(context.Context, time.Duration) error
	// count is told about each answer.
	count func(connector.Answer)
}

// graphError is a refusal by Graph. Its text has no message from Graph, because
// that can contain a student's name.
type graphError struct {
	status  int
	code    string
	message string
}

func (e *graphError) Error() string {
	text := fmt.Sprintf("Microsoft Graph refused with %d %s", e.status, strings.Trim(fmt.Sprintf("%.80q", e.code), `"`))
	if e.status == http.StatusForbidden {
		text += `. "enrollwright target check entra" lists missing permissions`
	}
	return text
}

func newGraphError(status int, body []byte) *graphError {
	var answer struct {
		Error struct{ Code, Message string }
	}
	_ = json.Unmarshal(body, &answer) // a proxy can answer with something else
	return &graphError{status, answer.Error.Code, answer.Error.Message}
}

func hasStatus(err error, status int) bool {
	e, ok := errors.AsType[*graphError](err)
	return ok && e.status == status
}

func isTemporary(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// retryAfter reads the header, which is a number of seconds or a date.
func retryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil && date.After(now) {
		return date.Sub(now)
	}
	return 0
}

// networkError leaves out the address, which can contain a username.
func networkError(ctx context.Context, what string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", what, ctx.Err())
	}
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		err = urlErr.Err
	}
	return &core.RetryableError{Err: fmt.Errorf("%s: %w", what, err)}
}

const batchPath = "/$batch"

// answerWith says how Graph answered, by the status.
func answerWith(status int) connector.Answer {
	switch {
	case status >= 200 && status < 300, status == http.StatusNotFound:
		return connector.AnswerOK
	case status == http.StatusTooManyRequests:
		return connector.AnswerThrottled
	}
	return connector.AnswerFailed
}

// call makes one request. The path starts with a slash, or is a whole address
// that Graph gave.
func (c *client) call(ctx context.Context, method, path string, body, out any) error {
	address := path
	if strings.HasPrefix(path, "/") {
		address = graphRoot + path
	} else if !strings.HasPrefix(path, graphRoot+"/") {
		return errors.New("an address from Microsoft Graph is on another server") // it would get the token
	}
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	const what = "connect to Microsoft Graph"
	refused := ""
	for {
		token, err := c.auth.get(ctx, refused)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(data))
		if err != nil {
			return errors.New("the address for Microsoft Graph is not valid") // err repeats it
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			c.count(connector.AnswerFailed)
			return networkError(ctx, what, err)
		}
		answer, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			c.count(connector.AnswerFailed)
			return networkError(ctx, what, err)
		}
		// A batch that worked has an answer for each request in it. Those count instead.
		if how := answerWith(resp.StatusCode); path != batchPath || how != connector.AnswerOK {
			c.count(how)
		}
		if resp.StatusCode == http.StatusUnauthorized && refused == "" {
			refused = token // it may have been revoked early
			continue
		}
		return c.result(resp.StatusCode, resp.Header.Get("Retry-After"), answer, out)
	}
}

// result reads the answer to a request, or to one in a batch.
func (c *client) result(status int, after string, body []byte, out any) error {
	if status >= 200 && status < 300 {
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(body, out); err != nil {
			return errors.New("the answer from Microsoft Graph can't be read") // err can repeat values
		}
		return nil
	}
	err := newGraphError(status, body)
	if isTemporary(status) {
		return &core.RetryableError{Err: err, After: retryAfter(after, c.now())}
	}
	return err
}

// repeat calls a read until it works or has failed for good. If the wait would
// not end in time, it returns the RetryableError at once.
func (c *client) repeat(ctx context.Context, read func() error) error {
	for try := 1; ; try++ {
		err := read()
		temporary, ok := errors.AsType[*core.RetryableError](err)
		if !ok || try == maxReads {
			return err
		}
		wait := max(temporary.After, time.Second<<(try-1))
		if deadline, ok := ctx.Deadline(); wait > longestWait || ok && c.now().Add(wait).After(deadline) {
			return err
		}
		if err := c.wait(ctx, wait); err != nil {
			return err
		}
	}
}

func (c *client) read(ctx context.Context, path string, out any) error {
	return c.repeat(ctx, func() error { return c.call(ctx, http.MethodGet, path, nil, out) })
}

type page[T any] struct {
	Value []T    `json:"value"`
	Next  string `json:"@odata.nextLink"`
}

// readAll reads every page.
func readAll[T any](ctx context.Context, c *client, path string) ([]T, error) {
	return readRest(ctx, c, page[T]{Next: path})
}

// readRest reads the pages after one that has been read.
func readRest[T any](ctx context.Context, c *client, p page[T]) ([]T, error) {
	all := p.Value
	for p.Next != "" {
		next := p.Next
		p = page[T]{} // or what the next page leaves out would stay
		if err := c.read(ctx, next, &p); err != nil {
			return nil, err
		}
		all = append(all, p.Value...)
	}
	return all, nil
}

// reply is the answer to one request in a batch.
type reply struct {
	ID      string            `json:"id"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`

	client *client
}

func (r reply) read(out any) error { return r.client.result(r.Status, "", r.Body, out) }

// batch makes up to batchSize reads in one request. Those that Graph is too busy
// for are repeated on their own.
func (c *client) batch(ctx context.Context, paths ...string) ([]reply, error) {
	type request struct {
		ID     string `json:"id"`
		Method string `json:"method"`
		URL    string `json:"url"`
	}
	var left []request
	for i, path := range paths {
		left = append(left, request{strconv.Itoa(i), http.MethodGet, path})
	}
	replies := make([]reply, len(paths))
	err := c.repeat(ctx, func() error {
		var answer struct{ Responses []reply }
		if err := c.call(ctx, http.MethodPost, batchPath, map[string]any{"requests": left}, &answer); err != nil {
			return err
		}
		byID := map[string]reply{}
		for _, r := range answer.Responses {
			byID[r.ID] = r
		}
		var busy []request
		var longest *core.RetryableError
		for _, req := range left {
			r, ok := byID[req.ID]
			if !ok {
				return errors.New("the answer from Microsoft Graph is incomplete")
			}
			c.count(answerWith(r.Status))
			after := ""
			for name, value := range r.Headers {
				if strings.EqualFold(name, "Retry-After") {
					after = value
				}
			}
			if isTemporary(r.Status) {
				temporary, _ := errors.AsType[*core.RetryableError](c.result(r.Status, after, r.Body, nil))
				if longest == nil || temporary.After > longest.After {
					longest = temporary
				}
				busy = append(busy, req)
				continue
			}
			r.client = c
			i, _ := strconv.Atoi(req.ID) // we made it
			replies[i] = r
		}
		if left = busy; longest != nil {
			return longest
		}
		return nil
	})
	return replies, err
}

// escape makes text safe in an address.
func escape(text string) string {
	return strings.ReplaceAll(url.QueryEscape(text), "+", "%20")
}

// equals is a $filter for one value.
func equals(property, value string) string {
	return "$filter=" + escape(property+" eq '"+strings.ReplaceAll(value, "'", "''")+"'")
}
