package miniflux

import "time"

// nowFunc is the clock the scheduler reads.
//
// It is a package-level variable so a test can pin "now" and assert which feeds
// a tick selects. That is the only way to exercise the due-feed boundary without
// sleeping: a feed is due when `next_check_at` has passed, and a test that had
// to wait for real time to pass would be a slow test that is still racy.
//
// It is read, never written, outside a test, so there is no synchronisation to
// get wrong.
var nowFunc = time.Now
