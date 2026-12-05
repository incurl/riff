package ui

// pagination is the shape upstream's `pagination.html` reads.
//
// The field names are the template's, so they are exported and keep upstream's
// spelling: the template is unmodified, and renaming one here would render a
// page-controls block with a missing value rather than an error.
type pagination struct {
	Route        string
	SearchQuery  string
	Total        int
	Offset       int
	ItemsPerPage int
	NextOffset   int
	LastOffset   int
	PrevOffset   int
	FirstOffset  int
	UnreadOnly   bool
	ShowNext     bool
	ShowLast     bool
	ShowFirst    bool
	ShowPrev     bool
}

// getPagination computes the page controls.
//
// Upstream's arithmetic, preserved exactly — including the `lastOffset -= items`
// when the total divides evenly, which is what stops "last page" pointing one
// page past the end.
func getPagination(route string, total, offset, itemsPerPage int) pagination {
	if itemsPerPage <= 0 {
		// A reader whose preference is 0 (or a corrupt one) would divide by
		// zero here. Falling back to the module's default page size is what
		// keeps the page renderable rather than a 500.
		itemsPerPage = defaultEntriesPerPage
	}

	nextOffset := 0
	prevOffset := 0

	firstOffset := 0
	lastOffset := (total / itemsPerPage) * itemsPerPage
	if lastOffset == total {
		lastOffset -= itemsPerPage
	}

	showNext := (total - offset) > itemsPerPage
	showPrev := offset > 0

	if showNext {
		nextOffset = offset + itemsPerPage
	}
	if showPrev {
		prevOffset = offset - itemsPerPage
	}

	return pagination{
		Route:        route,
		Total:        total,
		Offset:       offset,
		ItemsPerPage: itemsPerPage,
		ShowNext:     showNext,
		ShowLast:     showNext,
		NextOffset:   nextOffset,
		LastOffset:   lastOffset,
		ShowPrev:     showPrev,
		ShowFirst:    showPrev,
		PrevOffset:   prevOffset,
		FirstOffset:  firstOffset,
	}
}
