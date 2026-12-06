package state

import (
	"slices"
	"strconv"
	"strings"
)

// The Markdown projections.
//
// # These are DERIVED, never truth
//
// Nothing in this package parses these files back. They exist so an author can
// read (and `git diff`) the state without opening JSON, which is the workflow
// upstream supports. If one disagrees with the JSON beside it, the JSON wins and
// the projection is stale — rebuild with Save.
//
// The renderers are byte-compatible with upstream's `state-projections.ts`:
// same headers per language, same escaping, same trailing newline. That matters
// because these files live in a Git working tree: a differing blank line is a
// diff the author has to look at on every commit.

// RenderCurrentState renders `story/current_state.md`.
//
// Only ACTIVE facts are rendered. A fact whose validity has lapsed is history:
// it stays in the JSON (with its validUntilChapter) so the audit trail survives,
// but showing it as current would mislead the writer.
func RenderCurrentState(s CurrentStateState, language Language) string {
	title := "# 当前状态"
	chapterLabel := "当前章节"
	headers := []string{
		"| 主体 | 关系 / 属性 | 当前事实 | 生效章节 | 来源章节 |",
		"| --- | --- | --- | --- | --- |",
	}
	if language == LanguageEN {
		title = "# Current State"
		chapterLabel = "Current chapter"
		headers = []string{
			"| Subject | Predicate | Object | Valid from | Source chapter |",
			"| --- | --- | --- | --- | --- |",
		}
	}

	active := make([]CurrentStateFact, 0, len(s.Facts))
	for _, fact := range s.Facts {
		if fact.ActiveAt(s.Chapter) {
			active = append(active, fact)
		}
	}
	slices.SortStableFunc(active, func(left, right CurrentStateFact) int {
		if bySubject := compareText(left.Subject, right.Subject); bySubject != 0 {
			return bySubject
		}
		if byPredicate := compareText(left.Predicate, right.Predicate); byPredicate != 0 {
			return byPredicate
		}
		return compareText(left.Object, right.Object)
	})

	lines := []string{title, "", "> " + chapterLabel + ": " + strconv.Itoa(s.Chapter), ""}
	lines = append(lines, headers...)
	for _, fact := range active {
		cells := []string{
			fact.Subject,
			fact.Predicate,
			fact.Object,
			strconv.Itoa(fact.ValidFromChapter),
			strconv.Itoa(fact.SourceChapter),
		}
		lines = append(lines, "| "+joinCells(cells)+" |")
	}
	lines = append(lines, "")

	return strings.Join(lines, "\n")
}

// RenderHooks renders `story/pending_hooks.md`.
func RenderHooks(h HooksState, language Language) string {
	title := "# 伏笔池"
	headers := []string{
		"| hook_id | 起始章节 | 类型 | 状态 | 最近推进 | 预期回收 | 备注 |",
		"| --- | --- | --- | --- | --- | --- | --- |",
	}
	if language == LanguageEN {
		title = "# Pending Hooks"
		headers = []string{
			"| hook_id | start_chapter | type | status | last_advanced_chapter | expected_payoff | notes |",
			"| --- | --- | --- | --- | --- | --- | --- |",
		}
	}

	hooks := make([]HookRecord, len(h.Hooks))
	copy(hooks, h.Hooks)
	sortHooks(hooks)

	lines := []string{title, ""}
	lines = append(lines, headers...)
	for _, hook := range hooks {
		cells := []string{
			hook.HookID,
			strconv.Itoa(hook.StartChapter),
			hook.Type,
			string(hook.Status),
			strconv.Itoa(hook.LastAdvancedChapter),
			hook.ExpectedPayoff,
			hook.Notes,
		}
		lines = append(lines, "| "+joinCells(cells)+" |")
	}
	lines = append(lines, "")

	return strings.Join(lines, "\n")
}

// RenderChapterSummaries renders `story/chapter_summaries.md`.
func RenderChapterSummaries(s ChapterSummariesState, language Language) string {
	title := "# 章节摘要"
	headers := []string{
		"| 章节 | 标题 | 出场人物 | 关键事件 | 状态变化 | 伏笔动态 | 情绪基调 | 章节类型 |",
		"| --- | --- | --- | --- | --- | --- | --- | --- |",
	}
	if language == LanguageEN {
		title = "# Chapter Summaries"
		headers = []string{
			"| Chapter | Title | Characters | Key Events | State Changes | Hook Activity | Mood | Chapter Type |",
			"| --- | --- | --- | --- | --- | --- | --- | --- |",
		}
	}

	rows := make([]ChapterSummaryRow, len(s.Rows))
	copy(rows, s.Rows)
	sortSummaries(rows)

	lines := []string{title, ""}
	lines = append(lines, headers...)
	for _, row := range rows {
		cells := []string{
			strconv.Itoa(row.Chapter),
			row.Title,
			row.Characters,
			row.Events,
			row.StateChanges,
			row.HookActivity,
			row.Mood,
			row.ChapterType,
		}
		lines = append(lines, "| "+joinCells(cells)+" |")
	}
	lines = append(lines, "")

	return strings.Join(lines, "\n")
}

// joinCells escapes and joins one row's cells.
func joinCells(cells []string) string {
	escaped := make([]string, len(cells))
	for index, cell := range cells {
		escaped[index] = escapeTableCell(cell)
	}
	return strings.Join(escaped, " | ")
}

// escapeTableCell mirrors upstream's escaping: a pipe would end the cell, and a
// newline would end the row, so both are neutralised.
func escapeTableCell(value string) string {
	value = strings.ReplaceAll(value, "|", `\|`)
	value = strings.ReplaceAll(value, "\r\n", "<br>")
	value = strings.ReplaceAll(value, "\n", "<br>")
	return strings.TrimSpace(value)
}

// Projections renders all three Markdown views for a snapshot.
//
// The language comes from the manifest, which is why a projection cannot be
// rendered without one: upstream resolves it from `book.json`, this port takes it
// from the manifest the snapshot already carries.
func Projections(s Snapshot) (currentState, hooks, chapterSummaries string) {
	return RenderCurrentState(s.CurrentState, s.Manifest.Language),
		RenderHooks(s.Hooks, s.Manifest.Language),
		RenderChapterSummaries(s.ChapterSummaries, s.Manifest.Language)
}
