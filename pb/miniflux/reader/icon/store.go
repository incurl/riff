// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package icon

import "github.com/incurl/riff/pb/miniflux/model"

// Store is the slice of the data layer the icon checker writes through.
//
// Upstream passes its concrete `*storage.Storage`. An interface keeps this
// package BELOW pb/miniflux — it must not import the store, or the reader
// would depend on the module that depends on the reader.
type Store interface {
	// StoreFeedIcon points a feed at an icon, creating the icon row when the
	// content hash is new. It is idempotent: a feed that already points at
	// this exact icon costs one lookup and no write.
	StoreFeedIcon(userID, feedID string, icon *model.Icon) error
	// HasFeedIcon reports whether a feed already has an icon, which is what
	// makes the non-forced refresh skip the favicon fetch entirely.
	HasFeedIcon(feedID string) bool
}
