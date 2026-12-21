package storage

// PutBounded inserts or updates key/val in m while bounding the map to limit
// entries using FIFO eviction tracked in order.
func PutBounded[K comparable, V any](m map[K]V, order *[]K, limit int, key K, val V) bool {
	if limit <= 0 {
		return false
	}
	_, exists := m[key]
	if !exists {
		if len(*order) >= limit {
			delete(m, (*order)[0])
			*order = (*order)[1:]
		}
		*order = append(*order, key)
	}
	m[key] = val
	return exists
}
