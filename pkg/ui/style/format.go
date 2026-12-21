package style

import "fmt"

// FormatBytes formats a byte count using binary IEC units (B, KiB, MiB).
func FormatBytes(size int) string {
	if size >= 1<<20 {
		return fmt.Sprintf("%.1f MiB", float64(size)/(1<<20))
	}
	if size >= 1<<10 {
		return fmt.Sprintf("%.1f KiB", float64(size)/(1<<10))
	}
	return fmt.Sprintf("%d B", size)
}

// TruncateEllipsis truncates s to maxCells display columns, appending an ellipsis
// when s overflows and maxCells > 1.
func TruncateEllipsis(s string, maxCells int) string {
	if CellWidth(s) > maxCells && maxCells > 1 {
		return TruncateCells(s, maxCells-1) + "…"
	}
	return TruncateCells(s, maxCells)
}
