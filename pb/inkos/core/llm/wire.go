package llm

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"

	pkgerrors "github.com/pkg/errors"
)

// ssePayload is one decoded Server-Sent-Event frame.
type ssePayload struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
}

// parseSSELine decodes one line of the event stream.
//
// It returns (nil, false) for a line that carries no frame (blank line, comment,
// `event:` field) and (nil, true) for the terminal [DONE] marker, which the OpenAI
// dialect sends as its last frame.
func parseSSELine(line string) (*ssePayload, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, ":") || strings.HasPrefix(trimmed, "event:") {
		return nil, false
	}

	if !strings.HasPrefix(trimmed, "data:") {
		return nil, false
	}

	payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	if payload == "" {
		return nil, false
	}
	if payload == "[DONE]" {
		return nil, true
	}

	var frame ssePayload
	if err := json.Unmarshal([]byte(payload), &frame); err != nil {
		// A frame that does not parse is skipped rather than fatal: providers do
		// emit keep-alive payloads that are not JSON, and a stream that dies on one
		// is less useful than one that ignores it.
		return nil, false
	}

	return &frame, false
}

// httpError is a non-2xx answer from the provider.
type httpError struct {
	StatusCode int
	Body       string
}

// Error implements error.
func (e *httpError) Error() string {
	if e.Body == "" {
		return "inkos/llm: the provider answered HTTP " + strconv.Itoa(e.StatusCode)
	}
	return "inkos/llm: the provider answered HTTP " + strconv.Itoa(e.StatusCode) + ": " + e.Body
}

// Transient reports whether another attempt could succeed.
//
// The list is upstream's: 429 (rate limit), 502, 503 and 504. A 500 is NOT in it —
// a provider that fails internally usually keeps failing, and retrying it burns a
// stage's budget for nothing.
func (e *httpError) Transient() bool {
	switch e.StatusCode {
	case 429, 502, 503, 504:
		return true
	}
	return false
}

// httpStatusError reads a bounded error body and returns the typed error.
func httpStatusError(response *http.Response) error {
	// 4 KiB is enough for a provider's error message and small enough that a
	// misconfigured gateway returning a megabyte of HTML cannot exhaust memory.
	body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))

	return &httpError{
		StatusCode: response.StatusCode,
		Body:       strings.TrimSpace(string(body)),
	}
}

// isTransient classifies a failure for the retry loop.
func isTransient(err error) bool {
	var statusErr *httpError
	if pkgerrors.As(err, &statusErr) {
		return statusErr.Transient()
	}

	var partial *PartialResponseError
	if pkgerrors.As(err, &partial) {
		// An answer cut short by the token ceiling will be cut short again: retrying
		// it spends the budget twice for the same result. A DROPPED stream is worth
		// another attempt, which is why the reason decides.
		return partial.Reason != ReasonOutputLimit
	}

	var timeout *RequestTimeoutError
	if pkgerrors.As(err, &timeout) {
		return true
	}

	var inactivity *StreamInactivityError
	if pkgerrors.As(err, &inactivity) {
		return true
	}

	var netErr net.Error

	return pkgerrors.As(err, &netErr)
}

// isDeadlineExceeded reports whether a context timed out (as opposed to being
// cancelled by the caller, which is not a timeout the caller wants reported as one).
func isDeadlineExceeded(ctxErr, err error) bool {
	if ctxErr == nil {
		return false
	}
	if pkgerrors.Is(ctxErr, context.DeadlineExceeded) {
		return true
	}
	// A transport error whose message says the deadline passed is still a timeout.
	return strings.Contains(strings.ToLower(err.Error()), "deadline exceeded")
}
