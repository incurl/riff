package testutil

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// QueryCounter counts the SQL statements an app executes.
//
// It is the measuring instrument for the N+1 work: without a way to COUNT the
// queries a request makes, "the feed is faster now" is a claim, and a
// regression that re-adds a per-row query is invisible.
//
// # How it works
//
// PocketBase exposes no query hook of its own, but the dbx layer it is built
// on does: `dbx.DB.QueryLogFunc` and `dbx.DB.ExecLogFunc` are called for every
// statement. PocketBase sets them itself in dev mode (to print the SQL), and
// leaves them nil otherwise — so a test can install its own.
//
// The hooks live on the `*dbx.DB`, and the app reaches it through
// `app.ConcurrentDB().DB()`. A transactional app (`app.DB()` returning the
// `dualDBBuilder`) is not counted: the statement then runs on a transaction,
// whose dbx handle is separate.
//
// # Scope
//
// The counter is per app and per installation: `CountQueries` installs it and
// returns the handle, and the handle's `Count` is the number of statements
// since. Installing twice replaces the previous hook, and the old handle keeps
// counting what it saw (it stops seeing new statements).
type QueryCounter struct {
	mu    sync.Mutex
	count int
	// sqls keeps the statements, so a failing assertion can name the query
	// that was issued too many times.
	sqls []string
}

// CountQueries installs a query counter on the app and returns it.
//
// The counter is installed on BOTH the concurrent and the non-concurrent pools,
// because a write path uses the non-concurrent one and a read path the
// concurrent one; counting only one of them would report a number that does not
// match what the request actually did.
//
// The app must be bootstrapped: the pools are created during `Bootstrap()`.
func CountQueries(app core.App) *QueryCounter {
	counter := &QueryCounter{}

	install := func(builder dbx.Builder) {
		if builder == nil {
			return
		}
		// `*dbx.DB` IS the builder (it embeds `dbx.Builder`) and it is the
		// type that carries the `QueryLogFunc` / `ExecLogFunc` fields. The
		// assertion therefore looks for the concrete type, not for a `DB()`
		// accessor — `dbx.BaseBuilder` has one, but the app's builder is not
		// a `*BaseBuilder`.
		//
		// A transactional app returns PocketBase's own `dualDBBuilder`, which
		// is neither — so the statement is simply not counted there.
		db, ok := builder.(*dbx.DB)
		if !ok {
			return
		}
		db.QueryLogFunc = func(_ context.Context, _ time.Duration, sql string, _ *sql.Rows, _ error) {
			counter.add(sql)
		}
		db.ExecLogFunc = func(_ context.Context, _ time.Duration, sql string, _ sql.Result, _ error) {
			counter.add(sql)
		}
	}

	install(app.ConcurrentDB())
	install(app.NonconcurrentDB())

	return counter
}

// add records one statement.
func (c *QueryCounter) add(statement string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.count++
	c.sqls = append(c.sqls, statement)
}

// Count returns the number of statements counted so far.
func (c *QueryCounter) Count() int {
	if c == nil {
		return 0
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	return c.count
}

// Reset zeroes the counter, so a test can measure one phase of a request
// without the setup that preceded it.
func (c *QueryCounter) Reset() {
	if c == nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.count = 0
	c.sqls = nil
}

// Statements returns the statements counted so far, in order.
func (c *QueryCounter) Statements() []string {
	if c == nil {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	out := make([]string, len(c.sqls))
	copy(out, c.sqls)
	return out
}

// CountTable returns the number of counted statements that SELECT FROM the
// named table.
//
// It differs from [QueryCounter.CountMatching] in the way that matters for a
// table count: a query that merely NAMES the table is not a read of it. The
// collection lookup (`SELECT * FROM _collections WHERE name = 'forum_votes'`)
// names the table in its argument but reads `_collections`, and counting it
// as a read of `forum_votes` would make a page that reads the table ONCE look
// like it reads it twice.
func (c *QueryCounter) CountTable(table string) int {
	if c == nil {
		return 0
	}

	needle := "from `" + strings.ToLower(table) + "`"

	c.mu.Lock()
	defer c.mu.Unlock()

	count := 0
	for _, statement := range c.sqls {
		if strings.Contains(strings.ToLower(statement), needle) {
			count++
		}
	}
	return count
}

// CountMatching returns the number of counted statements that mention the
// given fragment (case-insensitive).
//
// It is the "how many queries hit this table" question, which is the one that
// distinguishes a batched read from a per-row one. Use
// [QueryCounter.CountTable] when a collection lookup would be counted as
// well.
func (c *QueryCounter) CountMatching(fragment string) int {
	if c == nil {
		return 0
	}

	needle := strings.ToLower(fragment)

	c.mu.Lock()
	defer c.mu.Unlock()

	count := 0
	for _, statement := range c.sqls {
		if strings.Contains(strings.ToLower(statement), needle) {
			count++
		}
	}
	return count
}
