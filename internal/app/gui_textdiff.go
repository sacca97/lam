//go:build gui

package app

import "slices"

// lineEdit puts n lines from at of the new text in the place of the old
// text's lines from one to before another.
type lineEdit struct{ from, to, at, n int }

const maxDiffWork = 4 << 20

// diffLines is what makes a into b, in order.
func diffLines(a, b []string) []lineEdit {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	x, y := a[pre:len(a)-suf], b[pre:len(b)-suf]
	if len(x) == 0 && len(y) == 0 {
		return nil
	}
	if len(x) == 0 || len(y) == 0 || len(x)*len(y) > maxDiffWork {
		return []lineEdit{{pre, pre + len(x), pre, len(y)}}
	}
	// The longest common subsequence, by table: what is left is small.
	w := len(y) + 1
	t := make([]int32, (len(x)+1)*w)
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				t[i*w+j] = t[(i+1)*w+j+1] + 1
			} else {
				t[i*w+j] = max(t[(i+1)*w+j], t[i*w+j+1])
			}
		}
	}
	var out []lineEdit
	for i, j := 0, 0; i < len(x) || j < len(y); {
		if i < len(x) && j < len(y) && x[i] == y[j] {
			i, j = i+1, j+1
			continue
		}
		e := lineEdit{from: pre + i, at: pre + j}
		for i < len(x) || j < len(y) {
			if i < len(x) && j < len(y) && x[i] == y[j] {
				break
			}
			if j >= len(y) || i < len(x) && t[(i+1)*w+j] >= t[i*w+j+1] {
				i++
			} else {
				j++
			}
		}
		e.to, e.n = pre+i, pre+j-e.at
		out = append(out, e)
	}
	return out
}

// mergeLines makes both the changes from base to mine and those from base to
// theirs. Where they are at the same place, both are left, between the marks
// git puts there; clashes is how many such places there are.
func mergeLines(base, mine, theirs []string) (out []string, clashes int) {
	m, t := diffLines(base, mine), diffLines(base, theirs)
	at := 0
	for len(m) > 0 || len(t) > 0 {
		// The next place that changed, as wide as the changes of both that
		// touch it.
		from, to := len(base), 0
		if len(m) > 0 {
			from, to = m[0].from, m[0].to
		}
		if len(t) > 0 && (len(m) == 0 || t[0].from < from) {
			from, to = t[0].from, t[0].to
		}
		var nm, nt int
		for grew := true; grew; {
			grew = false
			for nm < len(m) && m[nm].from <= to {
				to, nm, grew = max(to, m[nm].to), nm+1, true
			}
			for nt < len(t) && t[nt].from <= to {
				to, nt, grew = max(to, t[nt].to), nt+1, true
			}
		}
		out = append(out, base[at:from]...)
		a, b := applied(base, mine, m[:nm], from, to), applied(base, theirs, t[:nt], from, to)
		switch {
		case nt == 0 || slices.Equal(a, b):
			out = append(out, a...)
		case nm == 0:
			out = append(out, b...)
		default:
			clashes++
			out = append(append(append(append(append(out, "<<<<<<< yours"), a...), "======="), b...), ">>>>>>> on disk")
		}
		at, m, t = to, m[nm:], t[nt:]
	}
	return append(out, base[at:]...), clashes
}

// applied is the lines of base from one to before another with edits made.
func applied(base, nw []string, edits []lineEdit, from, to int) []string {
	var out []string
	for _, e := range edits {
		out = append(append(out, base[from:e.from]...), nw[e.at:e.at+e.n]...)
		from = e.to
	}
	return append(out, base[from:to]...)
}
