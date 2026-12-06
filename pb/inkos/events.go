package inkos

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/inkos/core/pipeline"
)

// heartbeatInterval keeps a quiet stream alive through a proxy.
//
// A chapter spends minutes inside one model call, so a stream can legitimately be
// silent for a while. Proxies and load balancers drop an idle response; a comment
// line every so often costs nothing and is ignored by every SSE client.
const heartbeatInterval = 15 * time.Second

// eventsHandler streams one run's progress as Server-Sent Events.
//
// # The wire format is load-bearing
//
// Every frame is `data: <json>` WITH A SPACE. A client that matches on `data: ` (as
// this instance's other SSE consumers do) silently ignores a frame written without
// one, and the symptom is not an error — it is a page that shows nothing and a
// console that stays clean.
//
// # What an event does NOT carry
//
// No story text. The events describe activity — which stage, how many characters,
// whether it finished — and the draft is fetched from the authenticated endpoints.
// That is deliberate: `EventSource` cannot set an Authorization header, so a client
// often puts the credential in the query string, which lands in a proxy log. Keeping
// prose out of the stream means a leaked URL leaks a character count.
//
// # It ends, it does not hang
//
// The stream closes when the run finishes, and the client is expected to reconnect:
// the next chapter's run is a new stream. A reader that disconnects stops the
// subscription — the deferred unsubscribe is what keeps the broker from filling a
// channel nobody reads.
func (m *Module) eventsHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	response := e.Response
	response.Header().Set("Content-Type", "text/event-stream")
	response.Header().Set("Cache-Control", "no-store")
	response.Header().Set("Connection", "keep-alive")
	// Stops a buffering reverse proxy from holding every frame until the end, which
	// would defeat the whole point.
	response.Header().Set("X-Accel-Buffering", "no")
	response.WriteHeader(http.StatusOK)

	flusher, canFlush := response.(http.Flusher)
	if !canFlush {
		// Without a flusher the frames arrive in one block at the end. Say so rather
		// than pretending: a stream that cannot stream is not a stream.
		return e.InternalServerError("this server cannot stream events", nil)
	}

	events, unsubscribe := m.progress.subscribe(record.Id)
	defer unsubscribe()

	context := e.Request.Context()
	heartbeat := time.NewTicker(heartbeatInterval)
	defer heartbeat.Stop()

	// An opening comment tells the client the stream is established before the first
	// stage starts, which is what a "connected" indicator should wait for.
	if _, writeErr := response.Write([]byte(": connected\n\n")); writeErr != nil {
		return nil
	}
	flusher.Flush()

	for {
		select {
		case <-context.Done():
			// The reader went away. Nothing to report and nothing to clean up beyond
			// the deferred unsubscribe.
			return nil

		case <-heartbeat.C:
			if _, writeErr := response.Write([]byte(": keep-alive\n\n")); writeErr != nil {
				return nil
			}
			flusher.Flush()

		case event, open := <-events:
			if !open {
				return nil
			}

			payload, marshalErr := json.Marshal(event)
			if marshalErr != nil {
				continue
			}

			// `data: ` with the space. See the comment above.
			if _, writeErr := response.Write([]byte("data: " + string(payload) + "\n\n")); writeErr != nil {
				return nil
			}
			flusher.Flush()

			// A finished or failed run ends the stream: the client reconnects for the
			// next chapter rather than holding a socket open forever.
			if event.Kind == pipeline.EventRunFinished || event.Kind == pipeline.EventRunFailed {
				return nil
			}
		}
	}
}
