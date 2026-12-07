package ledger

import (
	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
)

// The level and growth system.
//
// A member's level is DERIVED from their accumulated points, never stored
// as the authority. That is a deliberate choice with three consequences:
//
//   - an operator who changes a threshold re-levels everybody at once,
//     without a migration and without a stale row to reconcile;
//   - a member can never be stranded in a level they no longer qualify for;
//   - spending points cannot demote anybody, because the input is what was
//     EARNED (lifetime credits) rather than what is HELD.
//
// The level is recomputed on read, and the reconciliation cron re-checks
// every member's derived level against their points.

// Level is one rung of the ladder.
type Level struct {
	// ID is the row's id.
	ID string
	// Number is the level's ordinal, starting at 1.
	Number int
	// Name is the label.
	Name string
	// Threshold is the accumulated points needed to reach it.
	Threshold int64
	// Privileges are the forum privileges this level confers.
	Privileges []string
	// GroupID is the group a member at this level is placed in, when the
	// level grants one.
	GroupID string
	// Color and Icon are the badge's appearance.
	Color string
	Icon  string
}

// levelFromRecord projects a level row.
func levelFromRecord(record *core.Record) Level {
	return Level{
		ID:         record.Id,
		Number:     record.GetInt("level"),
		Name:       record.GetString("name"),
		Threshold:  int64(record.GetInt("threshold")),
		Privileges: decodeJSONStrings(record.Get("privileges")),
		GroupID:    record.GetString("group_id"),
		Color:      record.GetString("color"),
		Icon:       record.GetString("icon"),
	}
}

// LevelProgress is a member's standing on the ladder.
type LevelProgress struct {
	// Current is the level the member holds.
	Current Level
	// Next is the next level, absent at the top of the ladder.
	Next *Level
	// Points is the member's accumulated (earned) points, which is the
	// input the level is derived from.
	Points int64
	// ToNext is how many more points the next level needs. Zero at the
	// top.
	ToNext int64
	// Progress is the fraction of the way to the next level, 0..1. It is
	// 1 at the top of the ladder, where there is nothing left to reach.
	Progress float64
}

// ListLevels returns the ladder, lowest first.
func (e *Engine) ListLevels(app core.App) ([]Level, error) {
	collection, err := app.FindCollectionByNameOrId(e.levels)
	if err != nil {
		return nil, errors.Wrapf(err, "ledger: the %q collection is missing", e.levels)
	}

	records, err := app.FindRecordsByFilter(collection, "", "level", 0, 0)
	if err != nil {
		return nil, errors.Wrap(err, "ledger: the levels could not be read")
	}

	levels := make([]Level, 0, len(records))
	for _, record := range records {
		levels = append(levels, levelFromRecord(record))
	}

	return levels, nil
}

// LevelFor derives a member's standing from their accumulated points.
//
// The levels are read ONCE and the whole ladder is scanned in memory: the
// ladder is a handful of rows, and a per-level query would be N queries for
// a member whose points are already known.
//
// A member with no levels configured holds a zero level rather than an
// error, so a forum that has not set a ladder up still renders.
func (e *Engine) LevelFor(app core.App, points int64) (LevelProgress, error) {
	levels, err := e.ListLevels(app)
	if err != nil {
		return LevelProgress{}, err
	}

	progress := LevelProgress{Points: points, Progress: 1}

	if len(levels) == 0 {
		return progress, nil
	}

	current := levels[0]
	var next *Level

	for i, level := range levels {
		if points >= level.Threshold {
			current = level
			if i+1 < len(levels) {
				next = &levels[i+1]
			}
			continue
		}
		break
	}

	progress.Current = current
	progress.Next = next

	if next != nil {
		progress.ToNext = next.Threshold - points
		if progress.ToNext < 0 {
			progress.ToNext = 0
		}

		span := next.Threshold - current.Threshold
		if span > 0 {
			progress.Progress = float64(points-current.Threshold) / float64(span)
			if progress.Progress < 0 {
				progress.Progress = 0
			}
			if progress.Progress > 1 {
				progress.Progress = 1
			}
		}
	}

	return progress, nil
}

// MemberLevel reads a member's level progress.
func (e *Engine) MemberLevel(app core.App, userID string) (LevelProgress, AccountSummary, error) {
	summary, err := e.Summary(app, userID)
	if err != nil {
		return LevelProgress{}, AccountSummary{}, err
	}

	progress, err := e.LevelFor(app, summary.TotalIn)
	if err != nil {
		return LevelProgress{}, summary, err
	}

	return progress, summary, nil
}

// SaveLevel creates or updates a level.
//
// A duplicate level NUMBER is refused by the unique index, which is what
// keeps "which level is this?" answerable.
func (e *Engine) SaveLevel(app core.App, level Level) (Level, error) {
	if level.Number < 1 {
		return Level{}, errors.New("ledger: a level's number starts at 1")
	}
	if level.Threshold < 0 {
		return Level{}, errors.New("ledger: a level's threshold cannot be negative")
	}
	if level.Name == "" {
		return Level{}, errors.New("ledger: a level needs a name")
	}

	collection, err := app.FindCollectionByNameOrId(e.levels)
	if err != nil {
		return Level{}, errors.Wrapf(err, "ledger: the %q collection is missing", e.levels)
	}

	record, err := app.FindFirstRecordByFilter(collection, "level = {:level}",
		map[string]any{"level": level.Number})
	if err != nil || record == nil {
		record = core.NewRecord(collection)
	}

	record.Set("level", level.Number)
	record.Set("name", level.Name)
	record.Set("threshold", level.Threshold)
	record.Set("privileges", level.Privileges)
	record.Set("group_id", level.GroupID)
	record.Set("color", level.Color)
	record.Set("icon", level.Icon)

	if err := app.Save(record); err != nil {
		return Level{}, errors.Wrapf(err, "ledger: the level %d could not be saved", level.Number)
	}

	return levelFromRecord(record), nil
}

// DeleteLevel removes a level.
//
// Removing a level does not touch any member: levels are derived, so a
// member who qualified for it simply holds the next one down.
func (e *Engine) DeleteLevel(app core.App, number int) error {
	collection, err := app.FindCollectionByNameOrId(e.levels)
	if err != nil {
		return errors.Wrapf(err, "ledger: the %q collection is missing", e.levels)
	}

	record, err := app.FindFirstRecordByFilter(collection, "level = {:level}",
		map[string]any{"level": number})
	if err != nil || record == nil {
		return errors.Wrapf(ErrAccountNotFound, "level %d", number)
	}

	if err := app.Delete(record); err != nil {
		return errors.Wrapf(err, "ledger: the level %d could not be removed", number)
	}

	return nil
}
