package inkos

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/inkos/core/pipeline"
)

// TestProgress_FansOutToEveryListener pins the broker's job.
func TestProgress_FansOutToEveryListener(t *testing.T) {
	broker := newProgressBroker()

	first, stopFirst := broker.subscribe("book-1")
	defer stopFirst()
	second, stopSecond := broker.subscribe("book-1")
	defer stopSecond()

	require.Equal(t, 2, broker.subscriberCount("book-1"))

	broker.publish("book-1", pipeline.Event{Kind: pipeline.EventStageStarted, Chapter: 1})

	assert.Equal(t, pipeline.EventStageStarted, (<-first).Kind)
	assert.Equal(t, pipeline.EventStageStarted, (<-second).Kind)

	// Another book's listeners are unaffected: a run's progress is its book's.
	broker.publish("book-2", pipeline.Event{Kind: pipeline.EventRunFinished, Chapter: 9})
	select {
	case event := <-first:
		t.Fatalf("a book must not receive another book's events, got %+v", event)
	case <-time.After(50 * time.Millisecond):
	}
}

// TestProgress_DropsWhenAListenerIsBehind pins the non-blocking rule.
//
// The publisher is the goroutine feeding the model. If publish blocked on a slow
// listener it would pace the generation, so a full buffer must DROP — missing a
// progress count is invisible, stalling a chapter is not.
func TestProgress_DropsWhenAListenerIsBehind(t *testing.T) {
	broker := newProgressBroker()
	events, stop := broker.subscribe("book")
	defer stop()

	// Publish past the buffer without reading any of it.
	for index := 0; index < subscriberBuffer*3; index++ {
		broker.publish("book", pipeline.Event{Kind: pipeline.EventStageProgress, TotalChars: index})
	}

	drained := 0
	for {
		select {
		case <-events:
			drained++
			continue
		default:
		}

		break
	}

	assert.Equal(t, subscriberBuffer, drained,
		"the buffer must hold exactly its capacity and drop the rest")
}

// TestProgress_UnsubscribeStopsDelivery pins that a departed listener is forgotten.
func TestProgress_UnsubscribeStopsDelivery(t *testing.T) {
	broker := newProgressBroker()

	_, stop := broker.subscribe("book")
	stop()

	assert.Equal(t, 0, broker.subscriberCount("book"),
		"the book must be forgotten once its last listener leaves")

	// Publishing to a book with no listeners must not panic.
	broker.publish("book", pipeline.Event{Kind: pipeline.EventRunFinished})
}

// TestEvents_TheFrameIsDataWithASpace pins the WIRE FORMAT, which is the whole
// contract with a browser client.
//
// A frame written as `data:{...}` is ignored by a client matching on `data: ` — and
// the symptom is not an error, it is a page that shows nothing and a console that
// stays clean. That is the failure this assertion exists to prevent.
func TestEvents_TheFrameIsDataWithASpace(t *testing.T) {
	app := newTestApp(t)
	module := NewModule(app, Options{Version: "test"})
	require.NoError(t, RegisterModule(module))

	mux := buildMuxFor(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Streamed"}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	request, err := http.NewRequest(http.MethodGet,
		server.URL+"/ink/api/books/"+bookID+"/events", nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)

	response, err := server.Client().Do(request)
	require.NoError(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })

	require.Equal(t, http.StatusOK, response.StatusCode)
	assert.Contains(t, response.Header.Get("Content-Type"), "text/event-stream")

	lines := bufio.NewScanner(response.Body)

	// The opening comment establishes the stream before any stage runs.
	require.True(t, nextLine(t, lines), "expected the opening frame, got EOF")
	assert.Equal(t, ": connected", lines.Text())

	// Publish one event and read the frame it produces.
	module.progress.publish(bookID, pipeline.Event{
		Kind:       pipeline.EventStageProgress,
		Stage:      pipeline.StageWriter,
		Chapter:    1,
		TotalChars: 412,
	})

	require.True(t, nextLine(t, lines), "expected an event frame, got EOF")
	frame := lines.Text()

	assert.True(t, len(frame) > len("data: "), "the frame must carry a payload: %q", frame)
	assert.Equal(t, "data: ", frame[:6],
		"the frame must be `data: ` WITH a space; a client matching on that prefix ignores anything else")

	var decoded pipeline.Event
	require.NoError(t, json.Unmarshal([]byte(frame[6:]), &decoded), frame)
	assert.Equal(t, pipeline.EventStageProgress, decoded.Kind)
	assert.Equal(t, pipeline.StageWriter, decoded.Stage)
	assert.Equal(t, 412, decoded.TotalChars)

	// The run finishing closes the stream rather than holding the socket open.
	module.progress.publish(bookID, pipeline.Event{Kind: pipeline.EventRunFinished, Chapter: 1})
	for nextLine(t, lines) {
		if lines.Text() == "" {
			continue
		}
		break
	}
}

// nextLine advances the scanner, skipping the blank line between SSE frames.
func nextLine(t *testing.T, lines *bufio.Scanner) bool {
	t.Helper()

	for lines.Scan() {
		if lines.Text() != "" {
			return true
		}
	}

	if err := lines.Err(); err != nil && err != context.Canceled {
		t.Logf("stream read ended: %v", err)
	}

	return false
}
