package page

type Item struct {
	ID   string
	Rank int
}

// Page returns the items for a 1-based page number. A page past the end
// returns no items, and the final page is truncated to the slice length.
func Page(items []Item, page, size int) []Item {
	if size <= 0 || page < 1 {
		return nil
	}
	start := page * size
	if start >= len(items) {
		return nil
	}
	end := start + size
	if end > len(items) {
		end = len(items)
	}
	return items[start:end]
}
