package llm

import "strings"

// The reasoning-tag stripper.
//
// # Why it exists
//
// Some OpenAI-compatible services (MiniMax M2.x, gateways proxying DeepSeek-R1)
// inline their reasoning in the `content` field as a leading `<think>…</think>`
// block. Left alone, that reasoning becomes part of the chapter.
//
// # The rules, which are narrower than "strip think tags"
//
//   - Only a COMPLETE block at the START of the response is removed.
//   - A `<think>` appearing later in the body is left alone: it may be the author's
//     prose about the tag.
//   - An UNCLOSED leading block is left alone entirely. That case means the model
//     produced no actual answer, and stripping it would delete the only content
//     there is — turning a visible failure into an empty success, which is exactly
//     what this port refuses to do elsewhere.
//
// # It must stream
//
// The stripper is a state machine rather than a regex because it runs on token
// deltas: it buffers until it can prove whether a block is present, and emits
// nothing before it knows. Upstream's comment is the same: reasoning is never
// shown and then retracted, it simply never leaves the stripper.
type thinkStripperState int

const (
	stripperDetecting thinkStripperState = iota
	stripperInsideThink
	stripperPassthrough
)

const (
	thinkOpenTag  = "<think>"
	thinkCloseTag = "</think>"
)

// ThinkStripper strips one leading reasoning block from a stream of deltas.
type ThinkStripper struct {
	state   thinkStripperState
	pending string
}

// NewThinkStripper returns a stripper at the start of a response.
func NewThinkStripper() *ThinkStripper {
	return &ThinkStripper{state: stripperDetecting}
}

// Push feeds an incremental chunk and returns the text that may be appended to the
// answer. An empty result means "still deciding, or inside a reasoning block".
func (s *ThinkStripper) Push(chunk string) string {
	if s.state == stripperPassthrough {
		return chunk
	}

	s.pending += chunk

	if s.state == stripperDetecting {
		rest := strings.TrimLeft(s.pending, " \t\r\n")
		leadingWhitespace := len(s.pending) - len(rest)

		if len(rest) < len(thinkOpenTag) {
			if strings.HasPrefix(thinkOpenTag, rest) {
				// Cannot decide yet: keep buffering.
				return ""
			}
			s.state = stripperPassthrough
			out := s.pending
			s.pending = ""
			return out
		}

		if !strings.HasPrefix(rest, thinkOpenTag) {
			s.state = stripperPassthrough
			out := s.pending
			s.pending = ""
			return out
		}

		_ = leadingWhitespace
		s.state = stripperInsideThink
	}

	// Inside the block: wait for the closing tag.
	closeIndex := strings.Index(s.pending, thinkCloseTag)
	if closeIndex < 0 {
		return ""
	}

	s.state = stripperPassthrough
	after := s.pending[closeIndex+len(thinkCloseTag):]
	after = strings.TrimLeft(after, " \t\r\n")
	s.pending = ""

	return after
}

// Flush returns whatever is still buffered, at the end of a stream.
//
// An unclosed block is returned as-is, per the rule above.
func (s *ThinkStripper) Flush() string {
	out := s.pending
	s.pending = ""
	s.state = stripperPassthrough
	return out
}

// StripLeadingThinkBlock removes a leading complete reasoning block from a finished
// string. It is the non-streaming form of the same rules, and it goes through the
// same state machine so the two cannot drift.
func StripLeadingThinkBlock(text string) string {
	stripper := NewThinkStripper()
	return stripper.Push(text) + stripper.Flush()
}

// countChinese counts CJK unified ideographs and the common CJK punctuation range,
// which is what a reader watching progress actually counts.
func countChinese(text string) int {
	count := 0
	for _, char := range text {
		switch {
		case char >= 0x4E00 && char <= 0x9FFF: // CJK Unified Ideographs
			count++
		case char >= 0x3400 && char <= 0x4DBF: // Extension A
			count++
		case char >= 0xF900 && char <= 0xFAFF: // Compatibility Ideographs
			count++
		default:
			// Latin, punctuation, whitespace: not counted.
		}
	}
	return count
}
