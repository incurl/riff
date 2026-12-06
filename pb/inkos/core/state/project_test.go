package state

import (
	"strings"
	"testing"
)

// The projections are compared as EXACT BYTES, not substrings.
//
// They live in a Git working tree: a stray blank line is a diff the author has to
// read on every commit, and a differing table header is a merge conflict waiting
// to happen between a book maintained by InkOS and one maintained here.

// TestRenderHooks_MatchesUpstreamBytes pins the pending-hooks projection.
func TestRenderHooks_MatchesUpstreamBytes(t *testing.T) {
	state := HooksState{Hooks: []HookRecord{
		{
			HookID: "h2", StartChapter: 2, Type: "promise", Status: HookStatusProgressing,
			LastAdvancedChapter: 4, ExpectedPayoff: "the vow is kept", Notes: "pipes | and\nnewlines",
		},
		{
			HookID: "h1", StartChapter: 1, Type: "mystery", Status: HookStatusOpen,
			LastAdvancedChapter: 1, ExpectedPayoff: "the letter is read", Notes: "",
		},
	}}

	// h1 sorts before h2 (earlier start), the pipe is escaped and the newline
	// becomes <br>.
	expectedZH := strings.Join([]string{
		"# 伏笔池",
		"",
		"| hook_id | 起始章节 | 类型 | 状态 | 最近推进 | 预期回收 | 备注 |",
		"| --- | --- | --- | --- | --- | --- | --- |",
		"| h1 | 1 | mystery | open | 1 | the letter is read |  |",
		`| h2 | 2 | promise | progressing | 4 | the vow is kept | pipes \| and<br>newlines |`,
		"",
	}, "\n")

	if got := RenderHooks(state, LanguageZH); got != expectedZH {
		t.Errorf("zh projection differs\nexpected:\n%q\ngot:\n%q", expectedZH, got)
	}

	expectedEN := strings.Join([]string{
		"# Pending Hooks",
		"",
		"| hook_id | start_chapter | type | status | last_advanced_chapter | expected_payoff | notes |",
		"| --- | --- | --- | --- | --- | --- | --- |",
		"| h1 | 1 | mystery | open | 1 | the letter is read |  |",
		`| h2 | 2 | promise | progressing | 4 | the vow is kept | pipes \| and<br>newlines |`,
		"",
	}, "\n")

	if got := RenderHooks(state, LanguageEN); got != expectedEN {
		t.Errorf("en projection differs\nexpected:\n%q\ngot:\n%q", expectedEN, got)
	}
}

// TestRenderCurrentState_ShowsOnlyActiveFacts pins what the projection is FOR: the
// reader wants the present, not the archaeology. Lapsed facts stay in the JSON with
// their validity window so the audit trail survives, but they are not rendered as
// current.
func TestRenderCurrentState_ShowsOnlyActiveFacts(t *testing.T) {
	lapsed := 1
	state := CurrentStateState{
		Chapter: 2,
		Facts: []CurrentStateFact{
			{Subject: "Alice", Predicate: "trusts", Object: "Bob", ValidFromChapter: 2, SourceChapter: 2},
			{Subject: "Alice", Predicate: "trusts", Object: "Carol", ValidFromChapter: 1, ValidUntilChapter: &lapsed, SourceChapter: 1},
		},
	}

	rendered := RenderCurrentState(state, LanguageEN)

	if !strings.Contains(rendered, "Bob") {
		t.Errorf("the active fact must be rendered; got:\n%s", rendered)
	}
	if strings.Contains(rendered, "Carol") {
		t.Errorf("a lapsed fact must not be shown as current; got:\n%s", rendered)
	}
	if !strings.Contains(rendered, "> Current chapter: 2") {
		t.Errorf("the chapter banner is part of the format; got:\n%s", rendered)
	}
}

// TestRenderChapterSummaries_IsOrderedByChapter pins the row order even when the
// truth array is not sorted: the projection must not depend on insertion order.
func TestRenderChapterSummaries_IsOrderedByChapter(t *testing.T) {
	state := ChapterSummariesState{Rows: []ChapterSummaryRow{
		{Chapter: 2, Title: "Second"},
		{Chapter: 1, Title: "First"},
	}}

	rendered := RenderChapterSummaries(state, LanguageEN)

	first := strings.Index(rendered, "First")
	second := strings.Index(rendered, "Second")
	if first < 0 || second < 0 {
		t.Fatalf("both rows must be rendered; got:\n%s", rendered)
	}
	if first > second {
		t.Errorf("rows must be ordered by chapter; got:\n%s", rendered)
	}
}
