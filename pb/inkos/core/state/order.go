package state

import (
	"slices"
	"strings"
)

// The ordering helpers.
//
// # Why a comment about collation
//
// Upstream compares strings with JavaScript's `localeCompare`, which is
// LOCALE-AWARE (ICU). Go's `strings.Compare` is code-point order. For ASCII they
// agree, and for Han characters they agree when Node runs under its default
// `en-US` locale — ICU's root collation orders Han by code point there. They
// DIVERGE if the InkOS process runs under a `zh` locale, where `localeCompare`
// sorts by pinyin.
//
// So: this port orders by code point, which matches upstream in the configuration
// upstream actually ships with. If a book ever needs pinyin ordering to match a
// zh-locale InkOS exactly, `compareText` is the single seam to change — every
// ordering in this package goes through it, and nothing else would move.
func compareText(left, right string) int {
	return strings.Compare(left, right)
}

// sortHooks orders the hook pool: earliest start first, then least recently
// advanced, then by id so the order is total.
func sortHooks(hooks []HookRecord) {
	slices.SortStableFunc(hooks, func(left, right HookRecord) int {
		if left.StartChapter != right.StartChapter {
			return left.StartChapter - right.StartChapter
		}
		if left.LastAdvancedChapter != right.LastAdvancedChapter {
			return left.LastAdvancedChapter - right.LastAdvancedChapter
		}
		return compareText(left.HookID, right.HookID)
	})
}

// sortFacts orders the fact pool the way the reducer stores it: by predicate,
// then object.
func sortFacts(facts []CurrentStateFact) {
	slices.SortStableFunc(facts, func(left, right CurrentStateFact) int {
		if byPredicate := compareText(left.Predicate, right.Predicate); byPredicate != 0 {
			return byPredicate
		}
		return compareText(left.Object, right.Object)
	})
}

// sortSummaryRows orders summary rows by chapter.
func sortSummaries(rows []ChapterSummaryRow) {
	slices.SortStableFunc(rows, func(left, right ChapterSummaryRow) int { return left.Chapter - right.Chapter })
}
