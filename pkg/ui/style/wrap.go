package style

import (
	"unicode"
	"unicode/utf8"
)

// WrapCursor tracks row and column advancement for grapheme-aware terminal wrapping.
type WrapCursor struct {
	Row    int
	Column int
}

// WrapClusterWidth returns the rendered cell width of cluster at column within columns.
func WrapClusterWidth(cluster string, graphemeWidth, column, columns int) int {
	if cluster == "\t" {
		return min(TabAdvance(column, DefaultTabWidth), columns)
	}
	first, _ := utf8.DecodeRuneInString(cluster)
	if unicode.IsControl(first) {
		return 0
	}
	return graphemeWidth
}

// PrepareCluster computes the rendered cell width of cluster and wraps to the
// next row when it would exceed columns.
func (c *WrapCursor) PrepareCluster(cluster string, graphemeWidth, columns int) (cells int, wrapped bool) {
	if cluster == "\n" {
		return 0, false
	}
	cells = WrapClusterWidth(cluster, graphemeWidth, c.Column, columns)
	wrapped = c.Column > 0 && c.Column+cells > columns
	if wrapped {
		c.Row++
		c.Column = 0
		if cluster == "\t" {
			cells = min(TabAdvance(0, DefaultTabWidth), columns)
		}
	}
	return cells, wrapped
}

// AdvanceCluster advances the cursor after placing cluster with width cells.
func (c *WrapCursor) AdvanceCluster(cluster string, cells int) {
	if cluster == "\n" {
		c.Row++
		c.Column = 0
		return
	}
	first, _ := utf8.DecodeRuneInString(cluster)
	if cluster == "\t" || !unicode.IsControl(first) {
		c.Column += cells
	}
}

// AdvanceText advances the cursor across all grapheme clusters in text.
func (c *WrapCursor) AdvanceText(text string, columns int) {
	for i := 0; i < len(text); {
		cluster, gw, sz := NextGrapheme(text[i:])
		cells, _ := c.PrepareCluster(cluster, gw, columns)
		c.AdvanceCluster(cluster, cells)
		i += sz
	}
}
