package interactive

import "github.com/gni/loop/pkg/ui/input"

// ParseMouseEvent decodes SGR (\x1b[<b;x;yM/m) and X10 (\x1b[M + 3 bytes) mouse reports.
// Returned coordinates x, y are 1-based terminal columns and rows.
func ParseMouseEvent(key []byte) (btn, x, y int, release, ok bool) {
	ev, ok := input.ParseMouse(key)
	if !ok {
		return 0, 0, 0, false, false
	}
	return ev.Button, ev.X, ev.Y, ev.Release, true
}

// MouseWheelDelta returns -1 for scroll wheel up, +1 for scroll wheel down, or 0 otherwise.
func MouseWheelDelta(key []byte) int {
	ev, ok := input.ParseMouse(key)
	if !ok {
		return 0
	}
	return ev.WheelDelta()
}

// MouseLeftClick returns the 1-based (x, y) coordinates for a primary button press.
func MouseLeftClick(key []byte) (int, int, bool) {
	ev, ok := input.ParseMouse(key)
	if !ok || !ev.IsLeftClick() {
		return 0, 0, false
	}
	return ev.X, ev.Y, true
}

// MouseMotion returns the 1-based (x, y) coordinates for a pointer motion event.
func MouseMotion(key []byte) (int, int, bool) {
	ev, ok := input.ParseMouse(key)
	if !ok || !ev.IsMotion() {
		return 0, 0, false
	}
	return ev.X, ev.Y, true
}
