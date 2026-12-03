package apitest

// PageSlice returns the limit/offset window of s, mirroring SQL LIMIT/OFFSET
// semantics (an offset past the end is an empty page, never nil). Shared by
// the in-memory paging doubles in this package.
func PageSlice[T any](s []T, limit, offset int32) []T {
	if int(offset) >= len(s) {
		return make([]T, 0)
	}
	end := int(offset) + int(limit)
	if end > len(s) {
		end = len(s)
	}
	return append(make([]T, 0, end-int(offset)), s[int(offset):end]...)
}
