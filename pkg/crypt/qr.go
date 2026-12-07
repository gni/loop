package crypt

import (
	"fmt"
	"strings"
)

// Pure-Go ISO/IEC 18004 QR Code encoder (Versions 1..10, Byte mode, ECC Level M)
// with compact Unicode half-block terminal rendering.

type qrVersionSpec struct {
	version       int
	size          int
	totalCW       int
	dataCW        int
	ecPerBlock    int
	g1Blocks      int
	g1DataCW      int
	g2Blocks      int
	g2DataCW      int
	alignCenters  []int
	countBitsByte int
}

var qrLevelMSpecs = []qrVersionSpec{
	{version: 1, size: 21, totalCW: 26, dataCW: 16, ecPerBlock: 10, g1Blocks: 1, g1DataCW: 16, alignCenters: nil, countBitsByte: 8},
	{version: 2, size: 25, totalCW: 44, dataCW: 28, ecPerBlock: 16, g1Blocks: 1, g1DataCW: 28, alignCenters: []int{6, 18}, countBitsByte: 8},
	{version: 3, size: 29, totalCW: 70, dataCW: 44, ecPerBlock: 26, g1Blocks: 1, g1DataCW: 44, alignCenters: []int{6, 22}, countBitsByte: 8},
	{version: 4, size: 33, totalCW: 100, dataCW: 64, ecPerBlock: 18, g1Blocks: 2, g1DataCW: 32, alignCenters: []int{6, 26}, countBitsByte: 8},
	{version: 5, size: 37, totalCW: 134, dataCW: 86, ecPerBlock: 24, g1Blocks: 2, g1DataCW: 43, alignCenters: []int{6, 30}, countBitsByte: 8},
	{version: 6, size: 41, totalCW: 172, dataCW: 108, ecPerBlock: 16, g1Blocks: 4, g1DataCW: 27, alignCenters: []int{6, 34}, countBitsByte: 8},
	{version: 7, size: 45, totalCW: 196, dataCW: 124, ecPerBlock: 18, g1Blocks: 4, g1DataCW: 31, alignCenters: []int{6, 22, 38}, countBitsByte: 8},
	{version: 8, size: 49, totalCW: 242, dataCW: 154, ecPerBlock: 22, g1Blocks: 2, g1DataCW: 38, g2Blocks: 2, g2DataCW: 39, alignCenters: []int{6, 24, 42}, countBitsByte: 8},
	{version: 9, size: 53, totalCW: 292, dataCW: 182, ecPerBlock: 22, g1Blocks: 3, g1DataCW: 36, g2Blocks: 2, g2DataCW: 37, alignCenters: []int{6, 26, 46}, countBitsByte: 8},
	{version: 10, size: 57, totalCW: 346, dataCW: 216, ecPerBlock: 26, g1Blocks: 4, g1DataCW: 43, g2Blocks: 1, g2DataCW: 44, alignCenters: []int{6, 28, 50}, countBitsByte: 16},
}

// QRCode holds an encoded ISO/IEC 18004 QR matrix (true = dark module).
type QRCode struct {
	Version int
	Size    int
	Modules [][]bool
}

// EncodeQR encodes arbitrary UTF-8/ASCII bytes into an ISO/IEC 18004 QR code (ECC Level M).
func EncodeQR(payload string) (*QRCode, error) {
	data := []byte(payload)
	spec, err := selectQRSpec(len(data))
	if err != nil {
		return nil, err
	}

	dataCW := buildQRDataCodewords(data, spec)
	finalCW := interleaveQRBlocks(dataCW, spec)

	size := spec.size
	base := makeBoolGrid(size)
	isFunc := makeBoolGrid(size)

	placeFinder(base, isFunc, 0, 0)
	placeFinder(base, isFunc, 0, size-7)
	placeFinder(base, isFunc, size-7, 0)
	placeTiming(base, isFunc, size)
	placeAlignment(base, isFunc, spec.alignCenters)

	// Dark module always at (4*version + 9, 8)
	base[4*spec.version+9][8] = true
	isFunc[4*spec.version+9][8] = true

	reserveFormatAreas(isFunc, size)
	if spec.version >= 7 {
		placeVersionInfo(base, isFunc, spec.version, size)
	}
	placeDataBits(base, isFunc, finalCW, size)

	bestPenalty := int(^uint(0) >> 1)
	var bestGrid [][]bool
	for mask := range 8 {
		candidate := cloneBoolGrid(base)
		applyQRMask(candidate, isFunc, mask, size)
		writeFormatInfo(candidate, mask, size)
		if p := qrPenaltyScore(candidate, size); p < bestPenalty {
			bestPenalty = p
			bestGrid = candidate
		}
	}

	return &QRCode{Version: spec.version, Size: size, Modules: bestGrid}, nil
}

// RenderTerminal renders the QR code cleanly using Unicode half-blocks with a 2-module quiet zone.
// Dark modules render as white-on-black inverted blocks when invert=true (dark terminal default)
// so phone cameras read dark modules against a light quiet zone reliably on dark terminals.
func (q *QRCode) RenderTerminal(invertForDarkTerminal bool) string {
	if q == nil || q.Size == 0 {
		return ""
	}
	const quiet = 2
	total := q.Size + quiet*2
	isLit := func(r, c int) bool {
		dark := false
		if r >= quiet && r < quiet+q.Size && c >= quiet && c < quiet+q.Size {
			dark = q.Modules[r-quiet][c-quiet]
		}
		if invertForDarkTerminal {
			// On dark terminals, foreground glyph is light (white) and empty space is dark (black):
			// light background modules use foreground blocks; dark QR modules remain dark spaces.
			return !dark
		}
		return dark
	}

	var sb strings.Builder
	for r := 0; r < total; r += 2 {
		sb.WriteString("  ")
		for c := 0; c < total; c++ {
			top := isLit(r, c)
			bot := false
			if r+1 < total {
				bot = isLit(r+1, c)
			} else if invertForDarkTerminal {
				bot = true
			}
			switch {
			case top && bot:
				sb.WriteRune('█')
			case top && !bot:
				sb.WriteRune('▀')
			case !top && bot:
				sb.WriteRune('▄')
			default:
				sb.WriteRune(' ')
			}
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}

func selectQRSpec(byteLen int) (qrVersionSpec, error) {
	for _, spec := range qrLevelMSpecs {
		overheadBits := 4 + spec.countBitsByte
		if (overheadBits+byteLen*8+7)/8 <= spec.dataCW {
			return spec, nil
		}
	}
	return qrVersionSpec{}, fmt.Errorf("QR payload too large (%d bytes; max 213 bytes)", byteLen)
}

type qrBitBuffer struct {
	bits []bool
}

func (b *qrBitBuffer) appendBits(val uint32, count int) {
	for i := count - 1; i >= 0; i-- {
		b.bits = append(b.bits, ((val>>uint(i))&1) != 0)
	}
}

func buildQRDataCodewords(data []byte, spec qrVersionSpec) []byte {
	var bb qrBitBuffer
	// Byte mode indicator = 0100
	bb.appendBits(0b0100, 4)
	bb.appendBits(uint32(len(data)), spec.countBitsByte)
	for _, by := range data {
		bb.appendBits(uint32(by), 8)
	}
	maxBits := spec.dataCW * 8
	// Up to 4-bit terminator
	term := min(4, maxBits-len(bb.bits))
	if term > 0 {
		bb.appendBits(0, term)
	}
	// Pad to byte boundary
	for len(bb.bits)%8 != 0 {
		bb.bits = append(bb.bits, false)
	}
	out := make([]byte, 0, spec.dataCW)
	for i := 0; i < len(bb.bits); i += 8 {
		var v byte
		for j := range 8 {
			v <<= 1
			if bb.bits[i+j] {
				v |= 1
			}
		}
		out = append(out, v)
	}
	padBytes := [2]byte{0xEC, 0x11}
	for idx := 0; len(out) < spec.dataCW; idx++ {
		out = append(out, padBytes[idx&1])
	}
	return out
}

func gfMul(a, b byte) byte {
	var p byte
	for range 8 {
		if (b & 1) != 0 {
			p ^= a
		}
		hi := (a & 0x80) != 0
		a <<= 1
		if hi {
			a ^= 0x1D // x^8 + x^4 + x^3 + x^2 + 1 (0x11D)
		}
		b >>= 1
	}
	return p
}

func rsGeneratorPoly(degree int) []byte {
	poly := []byte{1}
	root := byte(1)
	for range degree {
		next := make([]byte, len(poly)+1)
		for j, coef := range poly {
			next[j] ^= coef
			next[j+1] ^= gfMul(coef, root)
		}
		poly = next
		root = gfMul(root, 2)
	}
	return poly
}

func rsRemainder(data []byte, ecLen int) []byte {
	gen := rsGeneratorPoly(ecLen)
	rem := make([]byte, ecLen)
	for _, d := range data {
		factor := d ^ rem[0]
		copy(rem, rem[1:])
		rem[ecLen-1] = 0
		for j := range ecLen {
			rem[j] ^= gfMul(gen[j+1], factor)
		}
	}
	return rem
}

func interleaveQRBlocks(dataCW []byte, spec qrVersionSpec) []byte {
	totalBlocks := spec.g1Blocks + spec.g2Blocks
	dataBlocks := make([][]byte, 0, totalBlocks)
	ecBlocks := make([][]byte, 0, totalBlocks)

	offset := 0
	for range spec.g1Blocks {
		blk := dataCW[offset : offset+spec.g1DataCW]
		offset += spec.g1DataCW
		dataBlocks = append(dataBlocks, blk)
		ecBlocks = append(ecBlocks, rsRemainder(blk, spec.ecPerBlock))
	}
	for range spec.g2Blocks {
		blk := dataCW[offset : offset+spec.g2DataCW]
		offset += spec.g2DataCW
		dataBlocks = append(dataBlocks, blk)
		ecBlocks = append(ecBlocks, rsRemainder(blk, spec.ecPerBlock))
	}

	out := make([]byte, 0, spec.totalCW)
	maxDataLen := max(spec.g1DataCW, spec.g2DataCW)
	for col := range maxDataLen {
		for _, blk := range dataBlocks {
			if col < len(blk) {
				out = append(out, blk[col])
			}
		}
	}
	for col := range spec.ecPerBlock {
		for _, blk := range ecBlocks {
			out = append(out, blk[col])
		}
	}
	return out
}

func makeBoolGrid(n int) [][]bool {
	g := make([][]bool, n)
	for i := range g {
		g[i] = make([]bool, n)
	}
	return g
}

func cloneBoolGrid(src [][]bool) [][]bool {
	dst := make([][]bool, len(src))
	for i := range src {
		dst[i] = append([]bool(nil), src[i]...)
	}
	return dst
}

func placeFinder(grid, isFunc [][]bool, top, left int) {
	size := len(grid)
	for dr := -1; dr <= 7; dr++ {
		for dc := -1; dc <= 7; dc++ {
			r, c := top+dr, left+dc
			if r < 0 || r >= size || c < 0 || c >= size {
				continue
			}
			isFunc[r][c] = true
			if dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6 {
				if dr == 0 || dr == 6 || dc == 0 || dc == 6 || (dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4) {
					grid[r][c] = true
				}
			}
		}
	}
}

func placeTiming(grid, isFunc [][]bool, size int) {
	for i := 8; i < size-8; i++ {
		dark := i%2 == 0
		grid[6][i] = dark
		isFunc[6][i] = true
		grid[i][6] = dark
		isFunc[i][6] = true
	}
}

func placeAlignment(grid, isFunc [][]bool, centers []int) {
	for _, r := range centers {
		for _, c := range centers {
			// Skip positions overlapping finder patterns
			if isFunc[r][c] {
				continue
			}
			for dr := -2; dr <= 2; dr++ {
				for dc := -2; dc <= 2; dc++ {
					isFunc[r+dr][c+dc] = true
					if dr == -2 || dr == 2 || dc == -2 || dc == 2 || (dr == 0 && dc == 0) {
						grid[r+dr][c+dc] = true
					}
				}
			}
		}
	}
}

func reserveFormatAreas(isFunc [][]bool, size int) {
	for i := range 9 {
		if i != 6 {
			isFunc[8][i] = true
			isFunc[i][8] = true
		}
	}
	for i := size - 8; i < size; i++ {
		isFunc[8][i] = true
		isFunc[i][8] = true
	}
}

func qrVersionBCH(version int) uint32 {
	rem := uint32(version) << 12
	for i := 17; i >= 12; i-- {
		if (rem & (1 << uint(i))) != 0 {
			rem ^= 0x1F25 << uint(i-12)
		}
	}
	return (uint32(version) << 12) | rem
}

func placeVersionInfo(grid, isFunc [][]bool, version, size int) {
	bits := qrVersionBCH(version)
	for i := range 18 {
		bit := ((bits >> uint(i)) & 1) != 0
		r := i / 3
		c := size - 11 + (i % 3)
		grid[r][c] = bit
		isFunc[r][c] = true
		grid[c][r] = bit
		isFunc[c][r] = true
	}
}

func qrFormatBCH(mask int) uint32 {
	// ECC Level M = 00
	data := uint32(mask & 7)
	rem := data << 10
	for i := 14; i >= 10; i-- {
		if (rem & (1 << uint(i))) != 0 {
			rem ^= 0x537 << uint(i-10)
		}
	}
	return ((data << 10) | rem) ^ 0x5412
}

func writeFormatInfo(grid [][]bool, mask, size int) {
	bits := qrFormatBCH(mask)
	bitAt := func(i uint) bool { return ((bits >> i) & 1) != 0 }

	// Top-left copy (MSB = bit 14 -> LSB = bit 0)
	// Horizontal row 8: cols 0,1,2,3,4,5,7,8 hold bits 14..7
	hCols := []int{0, 1, 2, 3, 4, 5, 7, 8}
	for idx, c := range hCols {
		grid[8][c] = bitAt(uint(14 - idx))
	}
	// Vertical col 8: rows 7,5,4,3,2,1,0 hold bits 6..0
	vRows := []int{7, 5, 4, 3, 2, 1, 0}
	for idx, r := range vRows {
		grid[r][8] = bitAt(uint(6 - idx))
	}

	// Second copy: bottom-left col 8 (rows size-1 down to size-7 hold bits 14..8)
	for idx := range 7 {
		grid[size-1-idx][8] = bitAt(uint(14 - idx))
	}
	// Top-right row 8 (cols size-8 to size-1 hold bits 7..0)
	for idx := range 8 {
		grid[8][size-8+idx] = bitAt(uint(7 - idx))
	}
}

func placeDataBits(grid, isFunc [][]bool, codewords []byte, size int) {
	bitIdx := 0
	totalBits := len(codewords) * 8
	upward := true
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for step := range size {
			r := step
			if upward {
				r = size - 1 - step
			}
			for dx := range 2 {
				c := right - dx
				if isFunc[r][c] {
					continue
				}
				dark := false
				if bitIdx < totalBits {
					dark = ((codewords[bitIdx/8] >> uint(7-(bitIdx%8))) & 1) != 0
					bitIdx++
				}
				grid[r][c] = dark
			}
		}
		upward = !upward
	}
}

func qrMaskBit(mask, r, c int) bool {
	switch mask {
	case 0:
		return (r+c)%2 == 0
	case 1:
		return r%2 == 0
	case 2:
		return c%3 == 0
	case 3:
		return (r+c)%3 == 0
	case 4:
		return (r/2+c/3)%2 == 0
	case 5:
		return (r*c)%2+(r*c)%3 == 0
	case 6:
		return ((r*c)%2+(r*c)%3)%2 == 0
	case 7:
		return ((r+c)%2+(r*c)%3)%2 == 0
	default:
		return false
	}
}

func applyQRMask(grid, isFunc [][]bool, mask, size int) {
	for r := range size {
		for c := range size {
			if !isFunc[r][c] && qrMaskBit(mask, r, c) {
				grid[r][c] = !grid[r][c]
			}
		}
	}
}

func qrPenaltyScore(grid [][]bool, size int) int {
	penalty := 0
	// Rule 1: runs of 5+ identical modules
	for r := range size {
		runLen := 1
		for c := 1; c < size; c++ {
			if grid[r][c] == grid[r][c-1] {
				runLen++
			} else {
				if runLen >= 5 {
					penalty += 3 + (runLen - 5)
				}
				runLen = 1
			}
		}
		if runLen >= 5 {
			penalty += 3 + (runLen - 5)
		}
	}
	for c := range size {
		runLen := 1
		for r := 1; r < size; r++ {
			if grid[r][c] == grid[r-1][c] {
				runLen++
			} else {
				if runLen >= 5 {
					penalty += 3 + (runLen - 5)
				}
				runLen = 1
			}
		}
		if runLen >= 5 {
			penalty += 3 + (runLen - 5)
		}
	}
	// Rule 2: 2x2 blocks
	for r := range size - 1 {
		for c := range size - 1 {
			v := grid[r][c]
			if grid[r][c+1] == v && grid[r+1][c] == v && grid[r+1][c+1] == v {
				penalty += 3
			}
		}
	}
	// Rule 3: finder-like patterns 10111010000 or 00001011101
	patA := [11]bool{true, false, true, true, true, false, true, false, false, false, false}
	patB := [11]bool{false, false, false, false, true, false, true, true, true, false, true}
	for r := range size {
		for c := 0; c <= size-11; c++ {
			matchA, matchB := true, true
			for k := range 11 {
				if grid[r][c+k] != patA[k] {
					matchA = false
				}
				if grid[r][c+k] != patB[k] {
					matchB = false
				}
			}
			if matchA || matchB {
				penalty += 40
			}
		}
	}
	for c := range size {
		for r := 0; r <= size-11; r++ {
			matchA, matchB := true, true
			for k := range 11 {
				if grid[r+k][c] != patA[k] {
					matchA = false
				}
				if grid[r+k][c] != patB[k] {
					matchB = false
				}
			}
			if matchA || matchB {
				penalty += 40
			}
		}
	}
	// Rule 4: dark module ratio deviation from 50%
	dark := 0
	for r := range size {
		for c := range size {
			if grid[r][c] {
				dark++
			}
		}
	}
	pct := dark * 100 / (size * size)
	diff := pct - 50
	if diff < 0 {
		diff = -diff
	}
	penalty += (diff / 5) * 10
	return penalty
}
