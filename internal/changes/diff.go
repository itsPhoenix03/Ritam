package changes

import (
	"bytes"
	"unicode/utf8"
)

// SplitLines cuts text into lines, each with its own line ending ("\n" or
// "\r\n") still on it, so lines compare by their exact bytes: a line whose
// ending changed is a changed line, and so is a last line that lost or
// gained its final line break.
func SplitLines(data []byte) []string {
	var out []string
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			out = append(out, string(data))
			break
		}
		out = append(out, string(data[:i+1]))
		data = data[i+1:]
	}
	return out
}

// binarySniff is how much of the start of a file is searched for a NUL byte.
const binarySniff = 8 << 10

// IsBinary reports whether content is not text to diff by lines: a NUL byte
// in its first 8 KiB, or bytes that are not valid UTF-8 anywhere in it.
func IsBinary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), binarySniff)], 0) >= 0 || !utf8.Valid(data)
}

// OpKind is what one run of a line diff does.
type OpKind byte

const (
	OpEqual  OpKind = '='
	OpDelete OpKind = '-'
	OpInsert OpKind = '+'
)

// DiffOp is one run of a line diff: lines a[A0:A1] are kept as b[B0:B1]
// (equal), removed (delete, B0 == B1 where they were), or b[B0:B1] are added
// (insert, A0 == A1 where they go).
type DiffOp struct {
	Kind   OpKind
	A0, A1 int
	B0, B1 int
}

// Diff is the shortest line edit script from a to b: Myers' O(ND)
// algorithm, in its linear-space form (Myers 1986, "An O(ND) Difference
// Algorithm and Its Variations", section 4b), comparing lines by their exact
// bytes. Runs of equal, deleted and inserted lines alternate, in order, and
// cover both inputs; a deletion next to an insertion comes first.
func Diff(a, b []string) []DiffOp {
	ia, ib := intern(a, b)
	d := &differ{a: ia, b: ib}
	d.compare(0, len(ia), 0, len(ib))
	return d.ops(len(ia), len(ib))
}

// CountLines reports how many lines a diff from a to b adds and removes.
func CountLines(a, b []string) (added, removed int) {
	for _, op := range Diff(a, b) {
		switch op.Kind {
		case OpInsert:
			added += op.B1 - op.B0
		case OpDelete:
			removed += op.A1 - op.A0
		}
	}
	return added, removed
}

// CountLinesRoughly is CountLines for inputs too long to diff: the common
// lines at the start and the end are kept, and everything between counts as
// removed and added. It is exact when one stretch of lines changed, and
// never less than the true counts.
func CountLinesRoughly(a, b []string) (added, removed int) {
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	s := 0
	for s < len(a)-p && s < len(b)-p && a[len(a)-1-s] == b[len(b)-1-s] {
		s++
	}
	return len(b) - p - s, len(a) - p - s
}

// intern numbers the distinct lines, so the diff compares integers.
func intern(a, b []string) ([]int, []int) {
	ids := map[string]int{}
	num := func(lines []string) []int {
		out := make([]int, len(lines))
		for i, l := range lines {
			id, ok := ids[l]
			if !ok {
				id = len(ids)
				ids[l] = id
			}
			out[i] = id
		}
		return out
	}
	return num(a), num(b)
}

// differ collects the kept lines, in order: line matchA[k] of a is kept as
// line matchB[k] of b.
type differ struct {
	a, b           []int
	matchA, matchB []int
}

func (d *differ) keep(i, j int) {
	d.matchA = append(d.matchA, i)
	d.matchB = append(d.matchB, j)
}

// compare finds the kept lines of a[a0:a1] against b[b0:b1], in order.
func (d *differ) compare(a0, a1, b0, b1 int) {
	for a0 < a1 && b0 < b1 && d.a[a0] == d.b[b0] {
		d.keep(a0, b0)
		a0, b0 = a0+1, b0+1
	}
	s := 0
	for a1-s > a0 && b1-s > b0 && d.a[a1-1-s] == d.b[b1-1-s] {
		s++
	}
	if a0 < a1-s && b0 < b1-s {
		// A split that would not make either half smaller cannot happen
		// for a shortest script; the check keeps a mistake from recursing
		// for ever, at the cost of a longer script.
		if x, y, ok := d.split(a0, a1-s, b0, b1-s); ok && (x > a0 || y > b0) && (x < a1-s || y < b1-s) {
			d.compare(a0, x, b0, y)
			d.compare(x, a1-s, y, b1-s)
		}
	}
	for k := s; k > 0; k-- {
		d.keep(a1-k, b1-k)
	}
}

// split finds a point (x, y) that a shortest edit script from a[a0:a1] to
// b[b0:b1] passes through, by running the search from both corners at once
// until the two meet (the middle snake). It reports false when the ranges
// have no line in common. The ranges are non-empty and differ in their
// first and last lines.
//
// It follows the bisection of Neil Fraser's diff-match-patch, a widely used
// form of Myers' linear-space search: the furthest x reached on each
// diagonal, forwards in vf and backwards (from the far corner) in vb, with
// the diagonals that leave the grid dropped from the search.
func (d *differ) split(a0, a1, b0, b1 int) (int, int, bool) {
	n, m := a1-a0, b1-b0
	maxD := (n + m + 1) / 2
	// Diagonals -maxD to maxD are read, and the first step reads off+1.
	off, size := maxD, 2*maxD+2
	vf, vb := make([]int, size), make([]int, size)
	for i := range vf {
		vf[i], vb[i] = -1, -1
	}
	vf[off+1], vb[off+1] = 0, 0
	delta := n - m
	// With an odd delta the forward search is the one that meets the
	// backward one; with an even delta, the backward.
	front := delta%2 != 0
	fStart, fEnd, bStart, bEnd := 0, 0, 0, 0
	for dd := 0; dd < maxD; dd++ {
		for k := -dd + fStart; k <= dd-fEnd; k += 2 {
			var x int
			if k == -dd || (k != dd && vf[off+k-1] < vf[off+k+1]) {
				x = vf[off+k+1]
			} else {
				x = vf[off+k-1] + 1
			}
			y := x - k
			for x < n && y < m && d.a[a0+x] == d.b[b0+y] {
				x, y = x+1, y+1
			}
			vf[off+k] = x
			switch {
			case x > n:
				fEnd += 2 // off the right of the grid
			case y > m:
				fStart += 2 // off the bottom
			case front:
				if c := off + delta - k; c >= 0 && c < size && vb[c] != -1 && x >= n-vb[c] {
					return a0 + x, b0 + y, true
				}
			}
		}
		for k := -dd + bStart; k <= dd-bEnd; k += 2 {
			var x int
			if k == -dd || (k != dd && vb[off+k-1] < vb[off+k+1]) {
				x = vb[off+k+1]
			} else {
				x = vb[off+k-1] + 1
			}
			y := x - k
			for x < n && y < m && d.a[a1-1-x] == d.b[b1-1-y] {
				x, y = x+1, y+1
			}
			vb[off+k] = x
			switch {
			case x > n:
				bEnd += 2 // off the left
			case y > m:
				bStart += 2 // off the top
			case !front:
				if c := off + delta - k; c >= 0 && c < size && vf[c] != -1 && vf[c] >= n-x {
					fx := vf[c]
					return a0 + fx, b0 + fx - (c - off), true
				}
			}
		}
	}
	return 0, 0, false
}

// ops turns the kept lines into runs.
func (d *differ) ops(na, nb int) []DiffOp {
	var out []DiffOp
	add := func(op DiffOp) {
		if op.A0 == op.A1 && op.B0 == op.B1 {
			return
		}
		if k := len(out) - 1; k >= 0 && out[k].Kind == op.Kind {
			out[k].A1, out[k].B1 = op.A1, op.B1
			return
		}
		out = append(out, op)
	}
	i, j := 0, 0
	for k := range d.matchA {
		x, y := d.matchA[k], d.matchB[k]
		add(DiffOp{Kind: OpDelete, A0: i, A1: x, B0: j, B1: j})
		add(DiffOp{Kind: OpInsert, A0: x, A1: x, B0: j, B1: y})
		add(DiffOp{Kind: OpEqual, A0: x, A1: x + 1, B0: y, B1: y + 1})
		i, j = x+1, y+1
	}
	add(DiffOp{Kind: OpDelete, A0: i, A1: na, B0: j, B1: j})
	add(DiffOp{Kind: OpInsert, A0: na, A1: na, B0: j, B1: nb})
	return out
}
