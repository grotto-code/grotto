package main

import (
	"errors"
	"io"
	"strings"
)

// Minimal QR encoder (byte mode, ECC level L, versions 1-5, up to 106 bytes) with ANSI terminal rendering.

type qrSpec struct {
	ver, size, dataCW, ecCW int
	align                   []int
}

var qrSpecs = []qrSpec{
	{1, 21, 19, 7, nil},
	{2, 25, 34, 10, []int{6, 18}},
	{3, 29, 55, 15, []int{6, 22}},
	{4, 33, 80, 20, []int{6, 26}},
	{5, 37, 108, 26, []int{6, 30}},
}

func qrEncode(data []byte) ([][]bool, error) {
	var spec *qrSpec
	for i := range qrSpecs {
		if len(data)+2 <= qrSpecs[i].dataCW {
			spec = &qrSpecs[i]
			break
		}
	}
	if spec == nil {
		return nil, errors.New("qr payload too large")
	}

	cw := qrCodewords(data, spec.dataCW)
	ec := rsEncode(cw, spec.ecCW)
	bits := make([]bool, 0, (len(cw)+len(ec))*8+7)
	for _, b := range append(cw, ec...) {
		for i := 7; i >= 0; i-- {
			bits = append(bits, (b>>i)&1 == 1)
		}
	}

	n := spec.size
	grid := make([][]bool, n)
	fn := make([][]bool, n)
	for i := range grid {
		grid[i] = make([]bool, n)
		fn[i] = make([]bool, n)
	}
	placeFinders(grid, fn, n)
	placeTiming(grid, fn, n)
	for _, r := range spec.align {
		for _, c := range spec.align {
			if !fn[r][c] {
				placeAlign(grid, fn, r, c)
			}
		}
	}
	grid[n-8][8] = true
	fn[n-8][8] = true
	reserveFormat(fn, n)
	placeData(grid, fn, bits, n)

	bestMask, bestScore := 0, 1<<30
	var best [][]bool
	for m := 0; m < 8; m++ {
		cand := applyMask(grid, fn, m, n)
		placeFormat(cand, m, n)
		if s := qrPenalty(cand, n); s < bestScore {
			bestScore, bestMask, best = s, m, cand
		}
	}
	_ = bestMask
	return best, nil
}

func qrPrint(w io.Writer, grid [][]bool) {
	n := len(grid)
	quiet := 1
	at := func(r, c int) bool {
		return r >= 0 && r < n && c >= 0 && c < n && grid[r][c]
	}
	// Black foreground on white background, two vertical modules per terminal row
	for r := -quiet; r < n+quiet; r += 2 {
		var b strings.Builder
		b.WriteString("\033[30;47m")
		for c := -quiet; c < n+quiet; c++ {
			top, bot := at(r, c), at(r+1, c)
			switch {
			case top && bot:
				b.WriteString("\u2588")
			case top:
				b.WriteString("\u2580")
			case bot:
				b.WriteString("\u2584")
			default:
				b.WriteByte(' ')
			}
		}
		b.WriteString("\033[0m\n")
		io.WriteString(w, b.String())
	}
}

func qrCodewords(data []byte, capCW int) []byte {
	var bits []int
	push := func(v, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, (v>>i)&1)
		}
	}
	push(0b0100, 4)
	push(len(data), 8)
	for _, b := range data {
		push(int(b), 8)
	}
	for i := 0; i < 4 && len(bits) < capCW*8; i++ {
		bits = append(bits, 0)
	}
	for len(bits)%8 != 0 {
		bits = append(bits, 0)
	}
	out := make([]byte, 0, capCW)
	for i := 0; i < len(bits); i += 8 {
		var v byte
		for j := 0; j < 8; j++ {
			v = (v << 1) | byte(bits[i+j])
		}
		out = append(out, v)
	}
	pads := []byte{0xec, 0x11}
	for i := 0; len(out) < capCW; i++ {
		out = append(out, pads[i%2])
	}
	return out
}

func rsEncode(data []byte, ecLen int) []byte {
	var exp [512]byte
	var log [256]byte
	v := 1
	for i := 0; i < 255; i++ {
		exp[i], exp[i+255], log[v] = byte(v), byte(v), byte(i)
		v <<= 1
		if v&0x100 != 0 {
			v ^= 0x11d
		}
	}
	mul := func(a, b byte) byte {
		if a == 0 || b == 0 {
			return 0
		}
		return exp[int(log[a])+int(log[b])]
	}
	gen := make([]byte, ecLen+1)
	gen[0] = 1
	for i := 0; i < ecLen; i++ {
		root := exp[i]
		for j := i + 1; j > 0; j-- {
			gen[j] = gen[j] ^ mul(gen[j-1], root)
		}
	}
	rem := make([]byte, len(data)+ecLen)
	copy(rem, data)
	for i := 0; i < len(data); i++ {
		coef := rem[i]
		if coef == 0 {
			continue
		}
		for j := 0; j <= ecLen; j++ {
			rem[i+j] ^= mul(gen[j], coef)
		}
	}
	return rem[len(data):]
}

func placeFinders(grid, fn [][]bool, n int) {
	stamp := func(r0, c0 int) {
		for dr := -1; dr <= 7; dr++ {
			for dc := -1; dc <= 7; dc++ {
				r, c := r0+dr, c0+dc
				if r < 0 || r >= n || c < 0 || c >= n {
					continue
				}
				fn[r][c] = true
				in := dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6
				border := dr == 0 || dr == 6 || dc == 0 || dc == 6
				center := dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4
				grid[r][c] = in && (border || center)
			}
		}
	}
	stamp(0, 0)
	stamp(0, n-7)
	stamp(n-7, 0)
}

func placeTiming(grid, fn [][]bool, n int) {
	for i := 8; i < n-8; i++ {
		dark := i%2 == 0
		if !fn[6][i] {
			grid[6][i], fn[6][i] = dark, true
		}
		if !fn[i][6] {
			grid[i][6], fn[i][6] = dark, true
		}
	}
}

func placeAlign(grid, fn [][]bool, r0, c0 int) {
	for dr := -2; dr <= 2; dr++ {
		for dc := -2; dc <= 2; dc++ {
			r, c := r0+dr, c0+dc
			fn[r][c] = true
			grid[r][c] = dr == -2 || dr == 2 || dc == -2 || dc == 2 || (dr == 0 && dc == 0)
		}
	}
}

func reserveFormat(fn [][]bool, n int) {
	for i := 0; i < 9; i++ {
		if i != 6 {
			fn[8][i] = true
			fn[i][8] = true
		}
	}
	for i := 0; i < 8; i++ {
		fn[8][n-1-i] = true
		fn[n-1-i][8] = true
	}
}

func placeData(grid, fn [][]bool, bits []bool, n int) {
	idx, up := 0, true
	for c := n - 1; c > 0; c -= 2 {
		if c == 6 {
			c--
		}
		for i := 0; i < n; i++ {
			r := n - 1 - i
			if !up {
				r = i
			}
			for dc := 0; dc < 2; dc++ {
				col := c - dc
				if !fn[r][col] && idx < len(bits) {
					grid[r][col] = bits[idx]
					idx++
				}
			}
		}
		up = !up
	}
}

func applyMask(grid, fn [][]bool, mask, n int) [][]bool {
	out := make([][]bool, n)
	for r := 0; r < n; r++ {
		out[r] = make([]bool, n)
		for c := 0; c < n; c++ {
			v := grid[r][c]
			if !fn[r][c] && maskBit(mask, r, c) {
				v = !v
			}
			out[r][c] = v
		}
	}
	return out
}

func maskBit(mask, r, c int) bool {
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
	default:
		return ((r+c)%2+(r*c)%3)%2 == 0
	}
}

func placeFormat(grid [][]bool, mask, n int) {
	data := (0b01 << 3) | mask // ECC level L = 01
	rem := data << 10
	for i := 14; i >= 10; i-- {
		if (rem>>i)&1 == 1 {
			rem ^= 0x537 << (i - 10)
		}
	}
	bits := ((data << 10) | rem) ^ 0x5412
	b := func(i int) bool { return (bits>>i)&1 == 1 }
	for i := 0; i < 6; i++ {
		grid[8][i] = b(14 - i)
		grid[5-i][8] = b(5 - i)
	}
	grid[8][7] = b(8)
	grid[8][8] = b(7)
	grid[7][8] = b(6)
	for i := 0; i < 7; i++ {
		grid[n-1-i][8] = b(14 - i)
	}
	for i := 0; i < 8; i++ {
		grid[8][n-8+i] = b(7 - i)
	}
}

func qrPenalty(g [][]bool, n int) int {
	score := 0
	for r := 0; r < n; r++ {
		runR, runC := 1, 1
		for c := 1; c < n; c++ {
			if g[r][c] == g[r][c-1] {
				runR++
			} else {
				if runR >= 5 {
					score += runR - 2
				}
				runR = 1
			}
			if g[c][r] == g[c-1][r] {
				runC++
			} else {
				if runC >= 5 {
					score += runC - 2
				}
				runC = 1
			}
		}
		if runR >= 5 {
			score += runR - 2
		}
		if runC >= 5 {
			score += runC - 2
		}
	}
	for r := 0; r < n-1; r++ {
		for c := 0; c < n-1; c++ {
			v := g[r][c]
			if g[r][c+1] == v && g[r+1][c] == v && g[r+1][c+1] == v {
				score += 3
			}
		}
	}
	return score
}
