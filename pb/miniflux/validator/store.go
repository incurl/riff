// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package validator

// Store is the slice of the data layer the validators consult.
//
// Upstream passes its concrete `*storage.Storage`. An interface here keeps the
// validator package BELOW pb/miniflux — it must not import the store, or the
// reader would depend on the module that depends on the reader — and it lets a
// test drive every branch without a database.
//
// The methods are exactly the ones upstream's validators call. A validator that
// needed a new one would be a validator whose rules now depend on data it did
// not consult before, which is worth noticing.
type Store interface {
	// FeedURLExists reports whether the user already subscribes to this URL.
	FeedURLExists(userID, feedURL string) bool
	// AnotherFeedURLExists reports whether a DIFFERENT feed of this user
	// already has this URL — which is how a redirect to an already-subscribed
	// feed is caught.
	AnotherFeedURLExists(userID, feedID, feedURL string) bool
	// CategoryIDExists reports whether the category belongs to the user.
	CategoryIDExists(userID, categoryID string) (bool, error)
	// AnotherCategoryExists reports whether the user holds a DIFFERENT category
	// with this title.
	AnotherCategoryExists(userID, categoryID, title string) bool
	// CategoryTitleExists reports whether the user already holds a category
	// with this title.
	CategoryTitleExists(userID, title string) bool
}
