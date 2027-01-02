// SPDX-License-Identifier: AGPL-3.0-or-later

package connector

// Answer is how a directory answered one request. It says nothing about the request
// itself, so it can be counted and shown.
type Answer string

// The known answers.
const (
	// AnswerOK also means that the directory has no such thing, because looking for
	// something that may be missing is normal.
	AnswerOK        Answer = "ok"
	AnswerThrottled Answer = "throttled" // it asked for fewer requests
	AnswerFailed    Answer = "failed"    // any other refusal, or no answer
)

// Answers lists every Answer.
var Answers = []Answer{AnswerOK, AnswerThrottled, AnswerFailed}
