package pipeline

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/inkos/core/llm"
)

// recordingClient captures the messages a stage sends, so a test can assert on
// what the MODEL actually receives rather than on a composed string it built
// itself.
type recordingClient struct {
	sent []llm.Message
	// answer is what the model returns. A writer's answer is prose.
	answer string
}

func (*recordingClient) Provider() string { return "recording" }

func (*recordingClient) Model() string { return "recording-model" }

func (c *recordingClient) Chat(
	_ context.Context,
	messages []llm.Message,
	_ llm.Options,
	_ llm.ProgressFunc,
) (llm.Response, error) {
	c.sent = messages

	return llm.Response{Content: c.answer}, nil
}

// userMessage returns what the client was sent as the user turn.
func (c *recordingClient) userMessage() string {
	for _, message := range c.sent {
		if message.Role == llm.RoleUser {
			return message.Content
		}
	}

	return ""
}

// TestWriter_TheStyleGuideReachesTheModel pins the wiring that makes a style
// analysis DO something.
//
// # Why this test exists at all
//
// A capability nothing reads is a control that changes nothing. The analysis was
// stored on disk and reachable over HTTP, and no prompt carried it — so an author
// could analyse a reference, see it listed, and have every chapter ignore it. The
// assertion is on the messages the model RECEIVES, because that is the only place
// the guide has any effect.
func TestWriter_TheStyleGuideReachesTheModel(t *testing.T) {
	client := &recordingClient{answer: "The prose."}

	writer := NewWriter(client, "")

	const guide = "# Style guide\n\n## narrative_distance\n\n- Keep the narrator close to the body's sensations."

	input := Input{
		Request: Request{Chapter: 3, StyleGuide: guide},
		Artifacts: map[Stage]Output{
			StagePlanner:  {Text: "The plan."},
			StageComposer: {Text: "The brief."},
		},
	}

	_, err := writer.Run(context.Background(), input)
	require.NoError(t, err)

	message := client.userMessage()

	require.Contains(t, message, "## Style guide",
		"the writer must be told the chapter has a style guide")
	require.Contains(t, message, "Keep the narrator close to the body's sensations",
		"the guide's INSTRUCTIONS are what the model must see; the heading alone changes nothing")
	require.Contains(t, message, "The brief.",
		"the brief must still be there: a style guide governs HOW, not WHAT")
}

// TestWriter_NoStyleGuideLeavesNoHeading pins the other half.
//
// An empty request is the ordinary case — most books are written without a
// reference — and it must not emit an EMPTY section, because a model reading
// "## Style guide" followed by nothing will invent one.
func TestWriter_NoStyleGuideLeavesNoHeading(t *testing.T) {
	client := &recordingClient{answer: "The prose."}

	writer := NewWriter(client, "")

	input := Input{
		Request: Request{Chapter: 1},
		Artifacts: map[Stage]Output{
			StagePlanner:  {Text: "The plan."},
			StageComposer: {Text: "The brief."},
		},
	}

	_, err := writer.Run(context.Background(), input)
	require.NoError(t, err)

	require.NotContains(t, client.userMessage(), "Style guide",
		"a book with no reference must not be told it has a style guide")
}
