package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	pkgerrors "github.com/pkg/errors"
)

// Config configures one OpenAI-compatible client.
//
// The format is called "OpenAI-compatible" rather than "OpenAI" because that is
// what it is: a POST of `{model, messages, stream}` to a `/chat/completions`
// endpoint. Most hosted services and every local runtime speak it, which is why
// supporting it is the cheapest way to have no vendor lock-in.
type Config struct {
	// Provider is the label reported in logs and errors.
	Provider string
	// BaseURL is the API root, e.g. "https://api.openai.com/v1".
	BaseURL string
	// APIKey is sent as a bearer token. An empty key is allowed for a local
	// runtime that does not require one.
	APIKey string
	// Model is the model name sent with every request.
	Model string
	// Stream selects SSE streaming. A stage that needs progress reporting sets it.
	Stream bool

	// Temperature and MaxTokens are the client's defaults; a call may override them.
	Temperature *float64
	MaxTokens   int

	// Deadlines. Zero values fall back to the package defaults.
	FirstEventTimeout time.Duration
	IdleTimeout       time.Duration
	RequestTimeout    time.Duration

	// HTTPClient may be supplied to share a transport (proxies, timeouts).
	HTTPClient *http.Client
}

// OpenAIClient is a Client for an OpenAI-compatible endpoint.
type OpenAIClient struct {
	config Config
	http   *http.Client
}

// NewOpenAIClient validates a config and returns the client.
func NewOpenAIClient(config Config) (*OpenAIClient, error) {
	if strings.TrimSpace(config.Model) == "" {
		return nil, pkgerrors.New("inkos/llm: a model is required")
	}
	if strings.TrimSpace(config.BaseURL) == "" {
		return nil, pkgerrors.New("inkos/llm: a base URL is required")
	}

	if config.Provider == "" {
		config.Provider = "openai"
	}
	if config.FirstEventTimeout <= 0 {
		config.FirstEventTimeout = FirstEventTimeout
	}
	if config.IdleTimeout <= 0 {
		config.IdleTimeout = IdleTimeout
	}
	if config.RequestTimeout <= 0 {
		config.RequestTimeout = DefaultRequestTimeout
	}
	if config.MaxTokens <= 0 {
		config.MaxTokens = 8192
	}

	client := config.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 0}
	}

	return &OpenAIClient{config: config, http: client}, nil
}

// Provider implements Client.
func (c *OpenAIClient) Provider() string { return c.config.Provider }

// Model implements Client.
func (c *OpenAIClient) Model() string { return c.config.Model }

// Chat implements Client: one exchange, retried on a transient failure.
func (c *OpenAIClient) Chat(
	ctx context.Context,
	messages []Message,
	options Options,
	progress ProgressFunc,
) (Response, error) {
	var lastErr error

	for attempt := 0; attempt <= TransientRetries; attempt++ {
		response, err := c.chatOnce(ctx, messages, options, progress)
		if err == nil {
			return response, nil
		}

		// A cancellation the CALLER asked for is never retried: the pipeline shut
		// this stage down.
		if ctx.Err() != nil {
			return Response{}, err
		}

		lastErr = err
		if !isTransient(err) || attempt == TransientRetries {
			break
		}

		// A small, bounded backoff. Upstream leaves pacing to the caller, but a
		// retry immediately after a 429 is a retry that fails again.
		delay := time.Duration(250*(attempt+1)) * time.Millisecond
		select {
		case <-ctx.Done():
			return Response{}, lastErr
		case <-time.After(delay):
		}
	}

	return Response{}, lastErr
}

// chatOnce performs one attempt.
func (c *OpenAIClient) chatOnce(
	ctx context.Context,
	messages []Message,
	options Options,
	progress ProgressFunc,
) (Response, error) {
	body, err := c.requestBody(messages, options)
	if err != nil {
		return Response{}, err
	}

	if c.config.Stream {
		return c.stream(ctx, body, progress)
	}

	return c.buffered(ctx, body)
}

// requestBody builds the JSON request.
func (c *OpenAIClient) requestBody(messages []Message, options Options) ([]byte, error) {
	type wireMessage struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}

	wire := make([]wireMessage, 0, len(messages))
	for _, message := range messages {
		wire = append(wire, wireMessage{Role: string(message.Role), Content: message.Content})
	}

	payload := map[string]any{
		"model":    c.config.Model,
		"messages": wire,
	}

	maxTokens := c.config.MaxTokens
	if options.MaxTokens > 0 {
		maxTokens = options.MaxTokens
	}
	payload["max_tokens"] = maxTokens

	temperature := c.config.Temperature
	if options.Temperature != nil {
		temperature = options.Temperature
	}
	if temperature != nil {
		payload["temperature"] = *temperature
	}

	for key, value := range options.Extra {
		payload[key] = value
	}

	if c.config.Stream {
		// Ask for usage on the final frame: without it the cost of a long chapter is
		// invisible, and the pipeline reports usage per stage.
		payload["stream"] = true
		payload["stream_options"] = map[string]any{"include_usage": true}
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/llm: could not encode the request")
	}

	return encoded, nil
}

// newRequest builds the HTTP request with the bearer token.
func (c *OpenAIClient) newRequest(ctx context.Context, body []byte) (*http.Request, error) {
	endpoint := strings.TrimRight(c.config.BaseURL, "/") + "/chat/completions"

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/llm: could not build the request")
	}

	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream, application/json")
	request.Header.Set("User-Agent", "InkOS/2.0.0")
	if c.config.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+c.config.APIKey)
	}

	return request, nil
}

// buffered performs a request whose whole answer arrives at once.
//
// The deadline is ONE total deadline, not an inactivity clock: a buffered request
// has no events to be idle between.
func (c *OpenAIClient) buffered(ctx context.Context, body []byte) (Response, error) {
	requestCtx, cancel := context.WithTimeout(ctx, c.config.RequestTimeout)
	defer cancel()

	request, err := c.newRequest(requestCtx, body)
	if err != nil {
		return Response{}, err
	}

	response, err := c.http.Do(request)
	if err != nil {
		if isDeadlineExceeded(requestCtx.Err(), err) {
			return Response{}, &RequestTimeoutError{TimeoutMS: c.config.RequestTimeout.Milliseconds()}
		}
		return Response{}, pkgerrors.Wrap(err, "inkos/llm: the request failed")
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return Response{}, httpStatusError(response)
	}

	var payload struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
	}

	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return Response{}, pkgerrors.Wrap(err, "inkos/llm: could not decode the response")
	}
	if len(payload.Choices) == 0 {
		return Response{}, pkgerrors.New("inkos/llm: the response carried no choices")
	}

	content := StripLeadingThinkBlock(payload.Choices[0].Message.Content)

	// A buffered answer that stopped at the token ceiling is TRUNCATED. Returning it
	// as success would hand the pipeline half a chapter.
	if payload.Choices[0].FinishReason == "length" {
		return Response{}, &PartialResponseError{
			PartialContent: content,
			Reason:         ReasonOutputLimit,
			Cause:          pkgerrors.New("the model reached its output limit"),
		}
	}

	return Response{
		Content: content,
		Usage: Usage{
			PromptTokens:     payload.Usage.PromptTokens,
			CompletionTokens: payload.Usage.CompletionTokens,
			TotalTokens:      payload.Usage.TotalTokens,
		},
	}, nil
}

// stream performs a Server-Sent-Events request.
//
// # Why the events are read on a goroutine
//
// A blocking read cannot be cancelled. To enforce the first-event and idle
// deadlines the reads happen on a goroutine that publishes lines and its errors,
// and the loop below selects against those and the clocks.
func (c *OpenAIClient) stream(ctx context.Context, body []byte, progress ProgressFunc) (Response, error) {
	started := time.Now()

	request, err := c.newRequest(ctx, body)
	if err != nil {
		return Response{}, err
	}

	response, err := c.http.Do(request)
	if err != nil {
		return Response{}, pkgerrors.Wrap(err, "inkos/llm: the stream request failed")
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return Response{}, httpStatusError(response)
	}

	lines := make(chan string, 64)
	readErr := make(chan error, 1)

	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(response.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-ctx.Done():
				return
			}
		}

		if err := scanner.Err(); err != nil {
			readErr <- err
		}
	}()

	stripper := NewThinkStripper()
	answer := &strings.Builder{}
	var usage Usage
	finishReason := ""
	receivedAny := false

	firstEventClock := time.NewTimer(c.config.FirstEventTimeout)
	defer firstEventClock.Stop()

	idleClock := time.NewTimer(c.config.IdleTimeout)
	defer idleClock.Stop()
	if !idleClock.Stop() {
		<-idleClock.C
	}

	for {
		var clock <-chan time.Time
		stage := StageFirstEvent
		limit := c.config.FirstEventTimeout
		if receivedAny {
			clock = idleClock.C
			stage = StageIdle
			limit = c.config.IdleTimeout
		} else {
			clock = firstEventClock.C
		}

		select {
		case <-ctx.Done():
			return Response{}, &PartialResponseError{
				PartialContent: answer.String(),
				Reason:         ReasonInterrupted,
				Cause:          ctx.Err(),
			}

		case <-clock:
			return Response{}, &PartialResponseError{
				PartialContent: answer.String(),
				Reason:         ReasonInterrupted,
				Cause:          &StreamInactivityError{Stage: stage, TimeoutMS: limit.Milliseconds()},
			}

		case err := <-readErr:
			return Response{}, &PartialResponseError{
				PartialContent: answer.String(),
				Reason:         ReasonInterrupted,
				Cause:          err,
			}

		case line, ok := <-lines:
			if !ok {
				// The stream ended. Did the model say it was finished?
				if finishReason == "length" {
					return Response{}, &PartialResponseError{
						PartialContent: answer.String(),
						Reason:         ReasonOutputLimit,
						Cause:          pkgerrors.New("the model reached its output limit"),
					}
				}
				if finishReason == "" {
					return Response{}, &PartialResponseError{
						PartialContent: answer.String(),
						Reason:         ReasonInterrupted,
						Cause:          pkgerrors.New("the stream ended without a finish reason"),
					}
				}

				if progress != nil {
					progress(Progress{
						ElapsedMS:    time.Since(started).Milliseconds(),
						TotalChars:   len([]rune(answer.String())),
						ChineseChars: countChinese(answer.String()),
						Done:         true,
					})
				}

				return Response{Content: answer.String(), Usage: usage}, nil
			}

			if !receivedAny {
				receivedAny = true
				idleClock.Reset(c.config.IdleTimeout)
			}

			payload, done := parseSSELine(line)
			if done {
				continue
			}
			if payload == nil {
				continue
			}

			if payload.Usage != nil {
				usage = Usage{
					PromptTokens:     payload.Usage.PromptTokens,
					CompletionTokens: payload.Usage.CompletionTokens,
					TotalTokens:      payload.Usage.TotalTokens,
				}
			}

			for _, choice := range payload.Choices {
				if choice.FinishReason != "" {
					finishReason = choice.FinishReason
				}

				delta := stripper.Push(choice.Delta.Content)
				if delta == "" {
					continue
				}

				answer.WriteString(delta)
				if progress != nil {
					progress(Progress{
						ElapsedMS:    time.Since(started).Milliseconds(),
						TotalChars:   len([]rune(answer.String())),
						ChineseChars: countChinese(answer.String()),
					})
				}
			}
		}
	}
}
