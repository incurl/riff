// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package opml

import (
	"errors"

	"github.com/incurl/riff/pb/miniflux/model"
)

// ErrNoCategory is returned when an import names no category and the user has
// none to fall back on.
//
// Upstream's `storage.ErrNoCategory`. It is declared here rather than in the
// store because the OPML importer is the only caller that needs to tell "the
// user has no category yet" from a read failure, and the importer must not
// import the store.
var ErrNoCategory = errors.New("opml: the user has no category")

// Store is the slice of the data layer OPML import and export need.
//
// Upstream passes its concrete `*storage.Storage`. An interface keeps this
// package BELOW pb/miniflux — it must not import the store, or the reader
// would depend on the module that depends on the reader.
type Store interface {
	// Feeds returns a user's feeds with their categories resolved, which is
	// what an export writes out.
	Feeds(userID string) (model.Feeds, error)
	// FeedURLExists reports whether the user already subscribes to this URL, so
	// an import skips it rather than failing the whole document.
	FeedURLExists(userID, feedURL string) bool
	// CreateFeed inserts one imported feed.
	CreateFeed(feed *model.Feed) error
	// FirstCategory returns a user's first category, which is where a feed goes
	// when the OPML outline names no category.
	FirstCategory(userID string) (*model.Category, error)
	// CategoryByTitle returns a user's category by title.
	CategoryByTitle(userID, title string) (*model.Category, error)
	// CreateCategory inserts a category an import needed.
	CreateCategory(category *model.Category) error
}
