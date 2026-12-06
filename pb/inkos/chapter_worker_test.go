package inkos

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/inkos/core/llm"
	"github.com/incurl/riff/pb/jobs"
)

// quoteJSON renders a string as a JSON literal.
func quoteJSON(t *testing.T, value string) string {
	t.Helper()

	encoded, err := json.Marshal(value)
	require.NoError(t, err)

	return string(encoded)
}

// fakeModel answers each pipeline stage according to its system prompt.
//
// It is a real HTTP server rather than a stubbed llm.Client because the thing worth
// testing is the whole path — router, client, wire format, stage parsers — and a stub
// that bypassed the transport would leave the JSON contract untested, which is
// exactly where the settler's patch is checked.
func fakeModel(t *testing.T, chapter int) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("the request body did not decode: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		system := ""
		if len(request.Messages) > 0 {
			system = request.Messages[0].Content
		}

		var answer string

		switch {
		case strings.Contains(system, "You plan chapter"):
			answer = "PLAN: Alice leaves the village and meets the ferryman."
		case strings.Contains(system, "You turn a chapter plan"):
			answer = "BRIEF: dawn, the ferry, a promise made under duress."
		case strings.Contains(system, "You revise a chapter"):
			answer = "The road began at dawn, and Alice said nothing at all."
		case strings.Contains(system, "You write chapter"):
			answer = "The road began at dawn."
		case strings.Contains(system, "You read a chapter"):
			answer = fmt.Sprintf(`{
				"chapter": %d,
				"factOps": {"upsert": [{"subject": "Alice", "predicate": "trusts", "object": "the ferryman"}], "expire": []},
				"hookOps": {"upsert": [], "mention": [], "resolve": [], "defer": []},
				"newHookCandidates": [],
				"chapterSummary": {
					"chapter": %d, "title": "The Road Begins", "characters": "Alice",
					"events": "she leaves", "stateChanges": "trusts the ferryman",
					"hookActivity": "none", "mood": "hopeful", "chapterType": "opening"
				}
			}`, chapter, chapter)
		case strings.Contains(system, "You review a chapter"):
			answer = `{"observations": [], "blocking": false}`
		default:
			t.Errorf("unexpected stage prompt: %q", system)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%s},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`,
			quoteJSON(t, answer))
	}))
	t.Cleanup(server.Close)

	return server
}

// fakeOptions wires the module to a fake model.
func fakeOptions(serverURL string) Options {
	return Options{
		Providers: []llm.ProviderConfig{{Name: "fake", BaseURL: serverURL}},
		Stages:    map[string]llm.StageConfig{"default": {Provider: "fake", Model: "fake-model"}},
	}
}

// TestChapterWorker_WritesAChapterThroughTheQueueWorker is the end-to-end path this
// refactor is about: the queue worker runs the whole pipeline against a real HTTP
// model, and the chapter's truth lands in the book's FILES.
func TestChapterWorker_WritesAChapterThroughTheQueueWorker(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Long Road","language":"en"}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString, "the response must carry the book id as a string")
	require.NotEmpty(t, bookID)

	server := fakeModel(t, 1)
	module := NewModule(app, fakeOptions(server.URL))
	require.True(t, module.HasModel())

	require.NoError(t, module.ChapterWorker().WriteChapter(context.Background(), jobs.InkOSChapterTask{
		BookID:  bookID,
		Chapter: 1,
		Brief:   "She leaves at dawn.",
	}))

	store, err := module.stateStore(bookID)
	require.NoError(t, err)

	snapshot, err := store.Load()
	require.NoError(t, err)

	assert.Equal(t, 1, snapshot.Manifest.LastAppliedChapter)
	require.Len(t, snapshot.CurrentState.Facts, 1)
	assert.Equal(t, "the ferryman", snapshot.CurrentState.Facts[0].Object)
	require.Len(t, snapshot.ChapterSummaries.Rows, 1)
	assert.Equal(t, "The Road Begins", snapshot.ChapterSummaries.Rows[0].Title)

	// The operational row was written too: the queue is the record of WHAT ran, and
	// this is the record of what it cost.
	jobRows, err := app.FindRecordsByFilter(collectionJobs, "book_id = {:book}", "", 0, 0,
		map[string]any{"book": bookID})
	require.NoError(t, err)
	require.Len(t, jobRows, 1)
	assert.Equal(t, "completed", jobRows[0].GetString("status"))
	// Five model calls: planner, composer, writer, settler and auditor. A total
	// that counted only the drafting stages would understate the cost.
	assert.Equal(t, 5*18, jobRows[0].GetInt("prompt_tokens")+jobRows[0].GetInt("completion_tokens"))
}

// TestChapterWorker_APatchThatDoesNotDecodeIsRefused pins the settler's contract: a
// model answering prose instead of a patch must FAIL the run, not settle nothing.
func TestChapterWorker_APatchThatDoesNotDecodeIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Prose Please"}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString, "the response must carry the book id as a string")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)

		answer := "The road began at dawn."
		if len(request.Messages) > 0 && strings.Contains(request.Messages[0].Content, "You read a chapter") {
			answer = "I think Alice trusts the ferryman now." // prose, not a patch
		}

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%s},"finish_reason":"stop"}]}`, quoteJSON(t, answer))
	}))
	t.Cleanup(server.Close)

	module := NewModule(app, fakeOptions(server.URL))

	err := module.ChapterWorker().WriteChapter(context.Background(), jobs.InkOSChapterTask{BookID: bookID, Chapter: 1})
	require.Error(t, err, "a settler that answers prose must fail the run")
	assert.Contains(t, err.Error(), "does not decode")

	store, storeErr := module.stateStore(bookID)
	require.NoError(t, storeErr)
	snapshot, loadErr := store.Load()
	require.NoError(t, loadErr)
	assert.Equal(t, 0, snapshot.Manifest.LastAppliedChapter, "a refused run must not settle anything")
}

// TestChapterWorker_AGapIsRefusedBeforeAModelIsCalled pins that a stale chapter
// request costs nothing: the gap is caught from the loaded state.
func TestChapterWorker_AGapIsRefusedBeforeAModelIsCalled(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Out Of Order"}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString, "the response must carry the book id as a string")

	server := fakeModel(t, 5)
	module := NewModule(app, fakeOptions(server.URL))

	err := module.ChapterWorker().WriteChapter(context.Background(), jobs.InkOSChapterTask{BookID: bookID, Chapter: 5})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot follow")
}
