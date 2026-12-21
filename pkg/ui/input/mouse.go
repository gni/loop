package input

// MouseEvent represents a decoded SGR or X10 terminal mouse report.
// X and Y are 1-based terminal column and row coordinates.
type MouseEvent struct {
	Button  int
	X       int
	Y       int
	Release bool
}

// ParseMouse decodes SGR (\x1b[<b;x;yM/m) and X10 (\x1b[M + 3 bytes) mouse reports.
func ParseMouse(key []byte) (MouseEvent, bool) {
	if len(key) >= 6 && key[0] == 0x1b && key[1] == '[' && key[2] == '<' {
		last := key[len(key)-1]
		if last != 'M' && last != 'm' {
			return MouseEvent{}, false
		}
		var vals [3]int
		idx := 0
		hasDigit := false
		for i := 3; i < len(key)-1; i++ {
			c := key[i]
			if c >= '0' && c <= '9' {
				vals[idx] = vals[idx]*10 + int(c-'0')
				hasDigit = true
			} else if c == ';' && hasDigit && idx < 2 {
				idx++
				hasDigit = false
			} else {
				return MouseEvent{}, false
			}
		}
		if idx != 2 || !hasDigit {
			return MouseEvent{}, false
		}
		return MouseEvent{
			Button:  vals[0],
			X:       vals[1],
			Y:       vals[2],
			Release: last == 'm',
		}, true
	}
	if len(key) == 6 && key[0] == 0x1b && key[1] == '[' && key[2] == 'M' && key[3] >= 32 {
		btn := int(key[3] - 32)
		return MouseEvent{
			Button:  btn,
			X:       int(key[4] - 32),
			Y:       int(key[5] - 32),
			Release: btn&0xc3 == 3,
		}, true
	}
	return MouseEvent{}, false
}

// WheelDelta returns -1 for scroll wheel up, +1 for scroll wheel down, or 0 otherwise.
func (e MouseEvent) WheelDelta() int {
	if e.Release || e.Button&32 != 0 {
		return 0
	}
	switch e.Button & 0xc3 {
	case 64:
		return -1
	case 65:
		return 1
	default:
		return 0
	}
}

// IsLeftClick reports whether the event is a primary button press.
func (e MouseEvent) IsLeftClick() bool {
	return !e.Release && e.Button&32 == 0 && e.Button&0xc3 == 0
}

// IsMotion reports whether the event is a pointer motion report.
func (e MouseEvent) IsMotion() bool {
	return !e.Release && e.Button&64 == 0 && e.Button&32 != 0
}
