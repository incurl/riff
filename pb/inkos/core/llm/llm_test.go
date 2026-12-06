package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// newClient builds a client pointed at a test server.
func newClient(t *testing.T, handler http.Handler, stream bool, overrides func(*Config)) *OpenAIClient {
	t.Helper()

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	config := Config{
		Provider:          "test",
		BaseURL:           server.URL,
		APIKey:            "test-key",
		Model:             "test-model",
		Stream:            stream,
		FirstEventTimeout: 2 * time.Second,
		IdleTimeout:       2 * time.Second,
		RequestTimeout:    2 * time.Second,
	}
	if overrides != nil {
		overrides(&config)
	}

	client, err := NewOpenAIClient(config)
	if err != nil {
		t.Fatalf("client: %v", err)
	}

	return client
}

// TestChat_BufferedReturnsContentAndUsage pins the happy path.
func TestChat_BufferedReturnsContentAndUsage(t *testing.T) {
	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("expected the bearer token, got %q", got)
		}

		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("body: %v", err)
		}
		if body["model"] != "test-model" {
			t.Errorf("expected the model to be sent, got %v", body["model"])
		}

		fmt.Fprint(w, `{"choices":[{"message":{"content":"the chapter"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
	}), false, nil)

	response, err := client.Chat(context.Background(), []Message{{Role: RoleUser, Content: "write"}}, Options{}, nil)
	if err != nil {
		t.Fatalf("chat: %v", err)
	}

	if response.Content != "the chapter" {
		t.Errorf("expected the content, got %q", response.Content)
	}
	if response.Usage.TotalTokens != 30 {
		t.Errorf("expected usage to be reported, got %+v", response.Usage)
	}
}

// TestChat_ATruncatedAnswerIsAnError is the invariant that matters most.
//
// A model that stops at its token ceiling has produced half a chapter. Reporting
// that as success would have the pipeline write a scene ending mid-sentence and
// believe it worked, so it must be a failure carrying the code a caller branches on.
func TestChat_ATruncatedAnswerIsAnError(t *testing.T) {
	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"The wind rose and then"},"finish_reason":"length"}]}`)
	}), false, nil)

	_, err := client.Chat(context.Background(), []Message{{Role: RoleUser, Content: "write"}}, Options{}, nil)
	if err == nil {
		t.Fatal("a truncated answer must not be reported as success")
	}

	partial, ok := err.(*PartialResponseError)
	if !ok {
		t.Fatalf("expected a PartialResponseError, got %T: %v", err, err)
	}
	if partial.Code() != CodeModelOutputLimit {
		t.Errorf("expected code %q, got %q", CodeModelOutputLimit, partial.Code())
	}
	if partial.PartialContent == "" {
		t.Error("the partial text must be carried for diagnosis")
	}
}

// TestChat_TheStreamAssemblesFrames pins streaming assembly, progress reporting and
// usage from the final frame.
func TestChat_TheStreamAssemblesFrames(t *testing.T) {
	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, canFlush := w.(http.Flusher)

		for _, chunk := range []string{"The ", "road ", "begins."} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", chunk)
			if canFlush {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":7,\"total_tokens\":12}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}), true, nil)

	var reports int
	response, err := client.Chat(context.Background(),
		[]Message{{Role: RoleUser, Content: "write"}}, Options{},
		func(progress Progress) {
			reports++
			if progress.Done {
				t.Logf("done: %d chars, %d CJK", progress.TotalChars, progress.ChineseChars)
			}
		})
	if err != nil {
		t.Fatalf("chat: %v", err)
	}

	if response.Content != "The road begins." {
		t.Errorf("expected the frames assembled, got %q", response.Content)
	}
	if response.Usage.TotalTokens != 12 {
		t.Errorf("expected the final usage frame, got %+v", response.Usage)
	}
	if reports == 0 {
		t.Error("progress must be reported while streaming")
	}
}

// TestChat_AStreamWithoutAFinishReasonIsAnError pins the other truncation shape.
func TestChat_AStreamWithoutAFinishReasonIsAnError(t *testing.T) {
	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"half a sen\"}}]}\n\n")
	}), true, nil)

	_, err := client.Chat(context.Background(), []Message{{Role: RoleUser, Content: "write"}}, Options{}, nil)
	if err == nil {
		t.Fatal("a stream that never finishes must not be success")
	}
	if !strings.Contains(err.Error(), "finish reason") {
		t.Errorf("expected the missing-finish-reason failure, got %v", err)
	}
}

// TestChat_AQuietStreamTimesOut pins the inactivity deadline, which is what stops a
// stage hanging on a provider that opened the connection and went silent.
func TestChat_AQuietStreamTimesOut(t *testing.T) {
	release := make(chan struct{})

	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush() // headers, then nothing
		}
		<-release
	}), true, func(config *Config) {
		config.FirstEventTimeout = 150 * time.Millisecond
	})

	// Registered AFTER the server's cleanup so it runs BEFORE server.Close(), which
	// otherwise waits for the handler that is waiting on this channel.
	t.Cleanup(func() { close(release) })

	started := time.Now()
	_, err := client.Chat(context.Background(), []Message{{Role: RoleUser, Content: "write"}}, Options{}, nil)
	if err == nil {
		t.Fatal("a silent stream must time out")
	}
	if time.Since(started) > 3*time.Second {
		t.Errorf("the deadline must be enforced promptly, took %s", time.Since(started))
	}

	partial, ok := err.(*PartialResponseError)
	if !ok {
		t.Fatalf("expected a PartialResponseError, got %T: %v", err, err)
	}
	inactivity, ok := partial.Cause.(*StreamInactivityError)
	if !ok {
		t.Fatalf("expected the cause to be a StreamInactivityError, got %T", partial.Cause)
	}
	if inactivity.Stage != StageFirstEvent {
		t.Errorf("expected the first-event stage, got %q", inactivity.Stage)
	}
}

// TestChat_ATransientFailureIsRetried pins the retry policy: a 429 gets another
// attempt, and the retry SUCCEEDS rather than being reported.
func TestChat_ATransientFailureIsRetried(t *testing.T) {
	var attempts atomic.Int32

	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":"slow down"}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}), false, nil)

	response, err := client.Chat(context.Background(), []Message{{Role: RoleUser, Content: "write"}}, Options{}, nil)
	if err != nil {
		t.Fatalf("a 429 must be retried: %v", err)
	}
	if response.Content != "ok" {
		t.Errorf("expected the retry to succeed, got %q", response.Content)
	}
	if attempts.Load() != 2 {
		t.Errorf("expected exactly one retry, got %d attempts", attempts.Load())
	}
}

// TestChat_AClientErrorIsNotRetried pins the other half: a rejected request is not
// a transient failure, and retrying it spends the budget for the same rejection.
func TestChat_AClientErrorIsNotRetried(t *testing.T) {
	var attempts atomic.Int32

	client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"bad model"}`)
	}), false, nil)

	if _, err := client.Chat(context.Background(), []Message{{Role: RoleUser, Content: "write"}}, Options{}, nil); err == nil {
		t.Fatal("a 400 must fail")
	}
	if attempts.Load() != 1 {
		t.Errorf("a 400 must not be retried, got %d attempts", attempts.Load())
	}
}

// TestStripLeadingThinkBlock pins the reasoning-tag rules.
func TestStripLeadingThinkBlock(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"a complete leading block is removed", "<think>hmm</think>The road", "The road"},
		{"leading whitespace is tolerated", "  \n<think>hmm</think>  The road", "The road"},
		{"an unclosed block is KEPT", "<think>the model never answered", "<think>the model never answered"},
		{"a tag mid-text is untouched", "The road <think> is a tag", "The road <think> is a tag"},
		{"plain text passes through", "The road", "The road"},
		{"an empty input is empty", "", ""},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			if got := StripLeadingThinkBlock(testCase.input); got != testCase.expected {
				t.Errorf("expected %q, got %q", testCase.expected, got)
			}
		})
	}
}

// TestThinkStripper_StreamsWithoutLeakingReasoning pins the incremental form: no
// reasoning text is ever emitted, even when the tag arrives split across chunks.
func TestThinkStripper_StreamsWithoutLeakingReasoning(t *testing.T) {
	stripper := NewThinkStripper()

	var emitted strings.Builder
	for _, chunk := range []string{"<thi", "nk>secret reaso", "ning</thi", "nk>The ", "road"} {
		emitted.WriteString(stripper.Push(chunk))
	}
	emitted.WriteString(stripper.Flush())

	if strings.Contains(emitted.String(), "secret") {
		t.Errorf("reasoning must never be emitted, got %q", emitted.String())
	}
	if emitted.String() != "The road" {
		t.Errorf("expected the answer only, got %q", emitted.String())
	}
}
