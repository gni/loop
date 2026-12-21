package style

import (
	"io"
	"unicode/utf8"
)

// FindWriter walks Unwrap() chains up to depth 16 looking for a writer matching T.
func FindWriter[T any](w io.Writer) (T, bool) {
	var zero T
	for depth := 0; w != nil && depth < 16; depth++ {
		if matched, ok := w.(T); ok {
			return matched, true
		}
		uw, ok := w.(interface{ Unwrap() io.Writer })
		if !ok {
			return zero, false
		}
		next := uw.Unwrap()
		if next == nil || next == w {
			return zero, false
		}
		w = next
	}
	return zero, false
}

// SplitIncompleteUTF8 splits off an incomplete trailing UTF-8 rune sequence
// (at most 3 bytes) so streaming writers can hold it until the next chunk.
func SplitIncompleteUTF8(data []byte) (complete, pending []byte) {
	n := len(data)
	if n == 0 || data[n-1] < 0x80 {
		return data, nil
	}
	for back := 1; back <= 3 && back <= n; back++ {
		b := data[n-back]
		if b&0xC0 == 0x80 {
			continue
		}
		need := 0
		switch {
		case b&0xE0 == 0xC0:
			need = 2
		case b&0xF0 == 0xE0:
			need = 3
		case b&0xF8 == 0xF0:
			need = 4
		default:
			return data, nil
		}
		if back < need && !utf8.FullRune(data[n-back:]) {
			return data[:n-back], data[n-back:]
		}
		return data, nil
	}
	return data, nil
}
