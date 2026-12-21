package output

import "unicode/utf8"

// UTF8Prefix returns the longest prefix of s that is at most maxBytes long
// and ends on a UTF-8 rune boundary.
func UTF8Prefix(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// UTF8Suffix returns the longest suffix of s that is at most maxBytes long
// and starts on a UTF-8 rune boundary.
func UTF8Suffix(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	n := len(s) - maxBytes
	for n < len(s) && !utf8.RuneStart(s[n]) {
		n++
	}
	return s[n:]
}

// UTF8TailBytes returns a UTF-8-aligned tail slice of data capped at maxBytes
// (or the full slice when maxBytes <= 0) along with its starting offset.
func UTF8TailBytes(data []byte, maxBytes int) ([]byte, int) {
	start := 0
	if maxBytes > 0 {
		start = max(0, len(data)-maxBytes)
	}
	for start > 0 && start < len(data) && !utf8.RuneStart(data[start]) {
		start++
	}
	return data[start:], start
}
