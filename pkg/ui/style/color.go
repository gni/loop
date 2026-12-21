package style

import (
	"fmt"
	"image/color"
	"strings"
)

const hexUpperDigits = "0123456789ABCDEF"

type colorVal struct {
	R, G, B uint8
}

func (c colorVal) RGBA() (r, g, b, a uint32) {
	r = uint32(c.R) * 0x101
	g = uint32(c.G) * 0x101
	b = uint32(c.B) * 0x101
	a = 0xffff
	return
}

// Hex formats a colorVal as uppercase #RRGGBB.
func (c colorVal) Hex() string {
	buf := [7]byte{
		'#',
		hexUpperDigits[c.R>>4], hexUpperDigits[c.R&0x0f],
		hexUpperDigits[c.G>>4], hexUpperDigits[c.G&0x0f],
		hexUpperDigits[c.B>>4], hexUpperDigits[c.B&0x0f],
	}
	return string(buf[:])
}

// ColorHex formats any color.Color as #RRGGBB (or "" if nil).
func ColorHex(c color.Color) string {
	if cv := toColorVal(c); cv != nil {
		return cv.Hex()
	}
	return ""
}

func hexNibble(b byte) (uint8, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

// IsValidHexColor reports whether s is a valid #RGB or #RRGGBB hex color.
func IsValidHexColor(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) > 0 && s[0] == '#' {
		s = s[1:]
	}
	if len(s) != 3 && len(s) != 6 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if _, ok := hexNibble(s[i]); !ok {
			return false
		}
	}
	return true
}

// NormalizeHexColor converts #RGB or #RRGGBB (with or without leading '#') to #RRGGBB.
func NormalizeHexColor(s string) (string, bool) {
	cv, err := ParseColor(s)
	if err != nil {
		return "", false
	}
	return cv.Hex(), true
}

// ParseColor strictly parses #RGB or #RRGGBB (with optional leading '#').
func ParseColor(hex string) (colorVal, error) {
	s := strings.TrimSpace(hex)
	if len(s) > 0 && s[0] == '#' {
		s = s[1:]
	}
	switch len(s) {
	case 3:
		r, ok1 := hexNibble(s[0])
		g, ok2 := hexNibble(s[1])
		b, ok3 := hexNibble(s[2])
		if !ok1 || !ok2 || !ok3 {
			return colorVal{}, fmt.Errorf("invalid hex color %q", hex)
		}
		return colorVal{R: r<<4 | r, G: g<<4 | g, B: b<<4 | b}, nil
	case 6:
		r1, ok1 := hexNibble(s[0])
		r2, ok2 := hexNibble(s[1])
		g1, ok3 := hexNibble(s[2])
		g2, ok4 := hexNibble(s[3])
		b1, ok5 := hexNibble(s[4])
		b2, ok6 := hexNibble(s[5])
		if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 {
			return colorVal{}, fmt.Errorf("invalid hex color %q", hex)
		}
		return colorVal{R: r1<<4 | r2, G: g1<<4 | g2, B: b1<<4 | b2}, nil
	default:
		return colorVal{}, fmt.Errorf("invalid hex color %q", hex)
	}
}

func Color(hex string) colorVal {
	if cv, err := ParseColor(hex); err == nil {
		return cv
	}
	return colorVal{255, 255, 255}
}

// BlendColor linearly interpolates between colors a (t=0) and b (t=1).
func BlendColor(a, b color.Color, t float64) color.Color {
	ca, cb := toColorVal(a), toColorVal(b)
	if ca == nil {
		return b
	}
	if cb == nil {
		return a
	}
	if t <= 0 {
		return *ca
	}
	if t >= 1 {
		return *cb
	}
	return colorVal{
		R: uint8(float64(ca.R) + t*(float64(cb.R)-float64(ca.R)) + 0.5),
		G: uint8(float64(ca.G) + t*(float64(cb.G)-float64(ca.G)) + 0.5),
		B: uint8(float64(ca.B) + t*(float64(cb.B)-float64(ca.B)) + 0.5),
	}
}
