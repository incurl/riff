// Package llm is the model abstraction every pipeline stage talks to.
//
// It is ported from InkOS's `packages/core/src/llm/` (provider.ts in particular),
// and the parts that matter are the CONTRACTS rather than the vendor list:
//
//   - A stage calls Chat with messages and options, and gets content plus usage.
//   - Streaming is an implementation detail of the client: the caller passes an
//     optional progress callback and otherwise sees the same signature.
//   - A truncated answer is a FAILURE, never a short success. A half-written
//     chapter that reports success is the worst outcome for a writing pipeline, so
//     a stream that ends early, hits its token ceiling, or goes silent raises an
//     error carrying the text that arrived (for diagnosis only).
//   - Timeouts are of two kinds, because a stream and a buffered request fail
//     differently: a buffered request has ONE total deadline, while a stream has a
//     FIRST-EVENT deadline and then an IDLE deadline between events.
//
// Providers are pluggable: the OpenAI-compatible implementation here covers most
// hosted and self-hosted services, and Registry lets another format be added
// without touching a stage.
package llm

import (
	"context"
	"fmt"
	"time"
)

// Role is a message's author.
type Role string

// The three roles the pipeline uses. Upstream has exactly these.
const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message is one turn of a conversation.
type Message struct {
	Role    Role   `json:"role"`
	Content string `json:"content"`
}

// Usage is what the provider says the call cost.
type Usage struct {
	PromptTokens     int `json:"promptTokens"`
	CompletionTokens int `json:"completionTokens"`
	TotalTokens      int `json:"totalTokens"`
}

// Response is one model answer.
type Response struct {
	// Content is the answer, with any leading reasoning block stripped.
	Content string
	// Usage is reported as the provider gave it. A provider that omits usage
	// leaves this zero rather than guessing: an invented cost is worse than none.
	Usage Usage
}

// Options are the per-call knobs a stage may set.
type Options struct {
	// Temperature is a pointer because 0 is meaningful (deterministic) and must be
	// distinguishable from "unset, use the stage default".
	Temperature *float64
	// MaxTokens bounds the answer. Zero means the client's default.
	MaxTokens int
	// Extra is provider-specific knobs, passed through verbatim.
	Extra map[string]any
}

// Progress is the streaming monitor's report.
//
// It exists because a long generation can look hung. Upstream surfaces elapsed
// time and character counts so a UI can show movement, and counts CJK characters
// separately because a reader judges progress in characters, not tokens.
type Progress struct {
	ElapsedMS    int64
	TotalChars   int
	ChineseChars int
	// Done marks the final report.
	Done bool
}

// ProgressFunc receives a streaming report. It may be nil.
type ProgressFunc func(Progress)

// Client is one configured model.
//
// A Client is safe for concurrent use: the pipeline runs independent audit checks
// in parallel.
type Client interface {
	// Provider names the implementation, for logs and errors.
	Provider() string
	// Model names the model a call will use.
	Model() string
	// Chat performs one exchange, streaming internally when the client is
	// configured to stream. Progress may be nil.
	Chat(ctx context.Context, messages []Message, options Options, progress ProgressFunc) (Response, error)
}

// The error codes upstream attaches. They are the machine-readable contract.
const (
	// CodeRequestTimeout means a buffered request exceeded its total deadline.
	CodeRequestTimeout = "LLM_REQUEST_TIMEOUT"
	// CodeModelOutputLimit means the model stopped at its token ceiling.
	CodeModelOutputLimit = "MODEL_OUTPUT_LIMIT"
	// CodeStreamInterrupted means the stream ended before the model was done.
	CodeStreamInterrupted = "LLM_STREAM_INTERRUPTED"
	// CodeContextWindowExceeded means the prompt did not fit.
	CodeContextWindowExceeded = "CONTEXT_WINDOW_EXCEEDED"
	// CodeInactivity means no event arrived inside a stream deadline.
	CodeInactivity = "LLM_STREAM_INACTIVITY"
)

// Coded is implemented by every error in this package that carries a code.
type Coded interface {
	error
	Code() string
}

// InactivityStage names which stream deadline expired.
type InactivityStage string

// The two stream deadlines.
const (
	// StageFirstEvent is the wait for the FIRST event of a stream.
	StageFirstEvent InactivityStage = "first-event"
	// StageIdle is the wait between events once streaming has begun.
	StageIdle InactivityStage = "idle"
)

// StreamInactivityError reports a stream that went quiet.
type StreamInactivityError struct {
	Stage     InactivityStage
	TimeoutMS int64
}

// Error implements error.
func (e *StreamInactivityError) Error() string {
	if e.Stage == StageFirstEvent {
		return fmt.Sprintf("LLM stream produced no event within %dms", e.TimeoutMS)
	}
	return fmt.Sprintf("LLM stream produced no new event for %dms", e.TimeoutMS)
}

// Code returns the machine-readable code.
func (*StreamInactivityError) Code() string { return CodeInactivity }

// RequestTimeoutError reports a buffered request that ran out of time.
type RequestTimeoutError struct {
	TimeoutMS int64
}

// Error implements error.
func (e *RequestTimeoutError) Error() string {
	return fmt.Sprintf("LLM request did not complete within %dms", e.TimeoutMS)
}

// Code returns the machine-readable code.
func (*RequestTimeoutError) Code() string { return CodeRequestTimeout }

// PartialResponseError reports that content arrived but the answer is INCOMPLETE.
//
// # This error exists to stop a specific disaster
//
// Upstream's comment is explicit: after the retries are exhausted, fail honestly —
// never return partial content as success. A half-written chapter or setting file
// that reports success is the worst outcome for a writing pipeline. The partial
// text is carried for DIAGNOSIS only; a caller must not write it.
type PartialResponseError struct {
	PartialContent string
	Reason         string
	Cause          error
}

// The two reasons an answer comes back partial.
const (
	// ReasonOutputLimit means the model hit its token ceiling.
	ReasonOutputLimit = "output-limit"
	// ReasonInterrupted means the transport dropped the stream.
	ReasonInterrupted = "interrupted"
)

// Error implements error.
func (e *PartialResponseError) Error() string {
	return fmt.Sprintf("stream interrupted after %d chars (%s): %v",
		len([]rune(e.PartialContent)), e.Reason, e.Cause)
}

// Unwrap exposes the cause.
func (e *PartialResponseError) Unwrap() error { return e.Cause }

// Code returns the machine-readable code.
func (e *PartialResponseError) Code() string {
	if e.Reason == ReasonOutputLimit {
		return CodeModelOutputLimit
	}
	return CodeStreamInterrupted
}

// ContextWindowExceededError reports a prompt that does not fit.
//
// Upstream REFUSES rather than truncating: silently dropping the oldest context of
// a novel changes what the model is writing about, which is worse than stopping.
type ContextWindowExceededError struct {
	EstimatedInputTokens int
	ReservedOutputTokens int
	ContextWindow        int
	Model                string
}

// Error implements error.
func (e *ContextWindowExceededError) Error() string {
	return fmt.Sprintf(
		"context window guard: estimated input %d tokens + reserved output %d tokens exceeds the %d-token window of %q; compress the context before retrying",
		e.EstimatedInputTokens, e.ReservedOutputTokens, e.ContextWindow, e.Model)
}

// Code returns the machine-readable code.
func (*ContextWindowExceededError) Code() string { return CodeContextWindowExceeded }

// The upstream defaults, kept as constants so the numbers are greppable.
const (
	// TransientRetries is how many EXTRA attempts a transient failure gets.
	TransientRetries = 2
	// FirstEventTimeout is the default wait for a stream's first event.
	FirstEventTimeout = 120 * time.Second
	// PipelineFirstEventTimeout is the looser default inside the pipeline, where a
	// planning call over a whole book is expected to take minutes.
	PipelineFirstEventTimeout = 300 * time.Second
	// IdleTimeout is the default gap allowed between stream events.
	IdleTimeout = 90 * time.Second
	// PipelineIdleTimeout is the looser gap inside the pipeline.
	PipelineIdleTimeout = 180 * time.Second
	// DefaultRequestTimeout bounds a BUFFERED request.
	DefaultRequestTimeout = 300 * time.Second
)
