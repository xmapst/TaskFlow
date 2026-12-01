package models

import "math"

// PageBounds converts a 1-based page and a page size into LIMIT and OFFSET
// values. all is true when page is -1, meaning no pagination.
func PageBounds(page, pageSize int64) (limit, offset int64, all bool) {
	if page == -1 {
		return 0, 0, true
	}
	if page < 1 {
		page = 1
	}
	switch {
	case pageSize > 500:
		pageSize = 500
	case pageSize <= 0:
		pageSize = 10
	}
	// Saturate rather than allowing a huge page to wrap into the first page.
	offset = math.MaxInt64
	if page-1 <= math.MaxInt64/pageSize {
		offset = (page - 1) * pageSize
	}
	return pageSize, offset, false
}
