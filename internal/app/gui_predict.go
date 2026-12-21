//go:build gui

package app

import (
	"slices"
	"time"
	"unicode"

	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"github.com/charmbracelet/x/ansi"
)

// Typing on a host far away shows a round trip late. The predictor works out
// what the screen will show once the host has answered, and the window draws
// that over the terminal, which itself never holds a predicted character.
//
// What a program does with a key cannot be known: it may show it, swallow it
// (a password, a menu) or take it as a command. So nothing is shown on faith.
// Each key typed is followed, and only after the program has echoed some of
// them, one after the other at the cursor, are the next ones shown early. The
// proof is asked for again after every key that is not a character, after
// anything unexpected at the cursor, and when an echo is overdue.
//
// The text is followed in one row, from an anchor column up to the cursor:
// row and scrolling do not matter, as agents move their input line while
// they print above it.
type predictor struct {
	anchored bool
	anchor   int    // the column text starts at
	text     []rune // seen on the screen from there to the cursor
	ops      []predictOp
	ended    bool        // a key that is no character followed: ops is complete
	next     []predictOp // typed after it
	proven   int         // keys seen echoed since the last doubt
	inserts  bool        // the row goes on after the cursor and shifts: in the middle of a text
	after    string      // what followed the cursor when last seen
	lostAt   time.Time   // since when the row is not as expected; zero while it is
	rtt      time.Duration
	far      bool // rtt is long enough to be felt
}

// predictOp is a key typed whose echo has not been seen: a character, or a
// backspace when r is 0.
type predictOp struct {
	r  rune
	at time.Time
}

// predictRow is the cursor's row: what each cell holds ("" or " " when
// blank) and where the cursor is.
type predictRow struct {
	cell   func(x int) string
	cols   int
	cursor int
}

// prediction is what to draw over the cursor's row: runes from column from
// (0 for a blank), then the cursor.
type prediction struct {
	from   int
	runes  []rune
	cursor int
}

const (
	predictProof  = 2                     // keys echoed before the next are shown
	predictFrom   = 60 * time.Millisecond // a round trip felt; until below predictUntil
	predictUntil  = 45 * time.Millisecond
	predictGrace  = 120 * time.Millisecond // a program redraws in steps
	predictMargin = 3                      // cells kept free before the edge, where text wraps
	predictLong   = 400                    // text followed; then it starts over
	predictStale  = 3 * time.Second        // a key never echoed is forgotten
)

func blankCell(s string) bool { return s == "" || s == " " }

func (r predictRow) is(x int, c rune) bool {
	s := r.cell(x)
	return s == string(c) || c == ' ' && s == ""
}

// rest is what follows the cursor in its row.
func (r predictRow) rest() string {
	b := make([]byte, 0, 64)
	for x := r.cursor; x < r.cols; x++ {
		if s := r.cell(x); s != "" {
			b = append(b, s...)
		} else {
			b = append(b, ' ')
		}
	}
	for len(b) > 0 && b[len(b)-1] == ' ' {
		b = b[:len(b)-1]
	}
	return string(b)
}

// shows is whether text is on the row from the anchor to the cursor.
func (r predictRow) shows(anchor int, text []rune) bool {
	if anchor < 0 || anchor+len(text) != r.cursor {
		return false
	}
	for i, c := range text {
		if !r.is(anchor+i, c) {
			return false
		}
	}
	return true
}

// applyOps is text with ops done to it; ok is false when a backspace goes past
// its start.
func applyOps(text []rune, ops []predictOp) (out []rune, ok bool) {
	out = slices.Clone(text)
	for _, op := range ops {
		switch {
		case op.r != 0:
			out = append(out, op.r)
		case len(out) == 0:
			return nil, false
		default:
			out = out[:len(out)-1]
		}
	}
	return out, true
}

// typed notes a character sent to the program, or a backspace when r is 0.
func (p *predictor) typed(r rune, now time.Time, row predictRow) {
	if p.ended {
		if len(p.next) < predictLong {
			p.next = append(p.next, predictOp{r, now})
		}
		return
	}
	if len(p.ops) == 0 && !(p.anchored && row.shows(p.anchor, p.text)) {
		p.doubt()
		p.anchored, p.anchor, p.after = true, row.cursor, row.rest()
	}
	p.ops = append(p.ops, predictOp{r, now})
	if text, ok := applyOps(p.text, p.ops); !ok && p.anchored || len(text) > predictLong {
		p.other() // it deletes what was there before
	}
}

// other notes input that is not a character: what follows it is unknown until
// proven again. What was typed before it stays predicted.
func (p *predictor) other() {
	p.ended = true
	p.next = nil
	if len(p.ops) == 0 {
		p.restart()
	}
}

// reset forgets everything typed, on a paste say, or a new size.
func (p *predictor) reset() {
	p.doubt()
	p.ops, p.next, p.ended = nil, nil, false
}

// doubt drops the proof and the place.
func (p *predictor) doubt() {
	p.anchored, p.text, p.proven, p.inserts, p.after, p.lostAt = false, nil, 0, false, "", time.Time{}
}

// restart begins again with what was typed after the key that ended p.ops.
func (p *predictor) restart() {
	next := p.next
	p.reset()
	p.ops = next
}

// see compares the screen with what was typed. It is called on each frame.
func (p *predictor) see(now time.Time, row predictRow) {
	if p.anchored {
		if p.match(now, row, false) {
			p.lostAt = time.Time{}
		} else if p.lostAt.IsZero() {
			p.lostAt = now
		}
		if !p.lostAt.IsZero() && now.Sub(p.lostAt) >= predictGrace {
			if p.ended {
				p.restart()
			} else {
				p.doubt()
			}
		}
	}
	if len(p.ops) > 0 && p.anchored && now.Sub(p.ops[0].at) > p.overdue() {
		// A character typed and deleted leaves the row as it was: all is
		// done if the row looks so.
		if !p.match(now, row, true) {
			p.reset()
		}
	}
	if len(p.ops) == 0 && p.ended {
		p.restart()
	}
	if !p.anchored {
		p.find(now, row)
	}
}

// match advances over the keys whose effect the row shows: as few as will do,
// or as many when most.
func (p *predictor) match(now time.Time, row predictRow, most bool) bool {
	found := -1
	for i := 0; i <= len(p.ops); i++ {
		text, ok := applyOps(p.text, p.ops[:i])
		if !ok {
			break
		}
		if row.shows(p.anchor, text) {
			found = i
			if !most {
				break
			}
		}
	}
	if found < 0 || most && found == 0 {
		return false
	}
	if found == 0 {
		return true
	}
	rest := row.rest()
	p.inserts = rest != "" && rest == p.after
	p.after = rest
	p.took(now.Sub(p.ops[found-1].at))
	p.text, _ = applyOps(p.text, p.ops[:found])
	p.ops = slices.Clone(p.ops[found:])
	p.proven += found
	return true
}

// find looks for the end of what was typed just before the cursor, when
// typing began while earlier keys were still on their way. It is a guess, and
// proves nothing yet.
func (p *predictor) find(now time.Time, row predictRow) {
	for len(p.ops) > 0 && now.Sub(p.ops[0].at) > predictStale {
		p.ops = p.ops[1:]
	}
	for i := len(p.ops); i > 0; i-- {
		text, ok := applyOps(nil, p.ops[:i])
		if ok && len(text) > 0 && row.shows(row.cursor-len(text), text) {
			p.anchored, p.anchor, p.text = true, row.cursor-len(text), text
			p.after = row.rest()
			p.ops = slices.Clone(p.ops[i:])
			return
		}
	}
}

func (p *predictor) took(d time.Duration) {
	if p.rtt == 0 {
		p.rtt = d
	} else {
		p.rtt = (p.rtt*3 + d) / 4
	}
	switch {
	case p.rtt >= predictFrom:
		p.far = true
	case p.rtt < predictUntil:
		p.far = false
	}
}

// overdue is how long an echo may take before it is given up: not long once
// text is shown early, and long before, so that a slow link can be measured.
func (p *predictor) overdue() time.Duration {
	if p.proven < predictProof {
		return predictStale
	}
	return min(max(2*p.rtt+100*time.Millisecond, 300*time.Millisecond), predictStale)
}

// recheck is when to look again though nothing arrives; zero for never.
func (p *predictor) recheck() time.Time {
	if len(p.ops) == 0 || !p.anchored {
		return time.Time{}
	}
	at := p.ops[0].at.Add(p.overdue() + time.Millisecond)
	if !p.lostAt.IsZero() {
		if g := p.lostAt.Add(predictGrace); g.Before(at) {
			at = g
		}
	}
	return at
}

// show is what to draw early, or nil. see comes first.
func (p *predictor) show(row predictRow) *prediction {
	if !p.anchored || !p.lostAt.IsZero() || !p.far || p.proven < predictProof || len(p.ops) == 0 || p.inserts {
		return nil
	}
	text, ok := applyOps(p.text, p.ops)
	if !ok {
		return nil
	}
	same := 0
	for same < len(text) && same < len(p.text) && text[same] == p.text[same] {
		same++
	}
	// What is drawn over must be free, or hold the same: a suggestion of the
	// shell's that is being typed.
	deletes := same < len(p.text)
	free := true
	end := p.anchor + len(text)
	for x := row.cursor; x < min(row.cols, max(end, row.cursor)+predictMargin); x++ {
		free = free && blankCell(row.cell(x))
	}
	if !free {
		if deletes {
			return nil
		}
		for i := same; i < len(text); i++ {
			if !row.is(p.anchor+i, text[i]) {
				text = text[:i]
				break
			}
		}
		end = p.anchor + len(text)
	}
	if end+predictMargin > row.cols || same == len(text) && !deletes {
		return nil
	}
	out := &prediction{from: p.anchor + same, runes: slices.Clone(text[same:]), cursor: end}
	for x := end; x < row.cursor; x++ {
		out.runes = append(out.runes, 0)
	}
	return out
}

// In the view.

// cursorRow is the row the cursor is in, and its line; ok is false while it
// is not all in sight.
func (v *termView) cursorRow() (row predictRow, line *termLine, ok bool) {
	c := v.cursor
	if !c.ViewportHasValue || v.sub != 0 || int(c.ViewportY)+1 >= len(v.lines) {
		return row, nil, false
	}
	line = &v.lines[c.ViewportY+1]
	cells := line.cells
	return predictRow{cols: len(cells), cursor: int(c.ViewportX), cell: func(x int) string {
		if x < 0 || x >= len(cells) {
			return ""
		}
		return cells[x].text
	}}, line, line.valid && int(c.ViewportX) < len(cells)
}

// predictText notes text typed to a program on another machine.
func (v *termView) predictText(s string) {
	if v.predict == nil {
		return
	}
	row, _, ok := v.cursorRow()
	for _, r := range s {
		if !ok || !unicode.IsPrint(r) || ansi.StringWidth(string(r)) != 1 {
			v.predict.other()
			return
		}
		v.predict.typed(r, time.Now(), row)
	}
}

// predictKey notes a key that is not text.
func (v *termView) predictKey(name key.Name, mods key.Modifiers) {
	if v.predict == nil {
		return
	}
	if row, _, ok := v.cursorRow(); ok && name == key.NameDeleteBackward && mods == 0 {
		v.predict.typed(0, time.Now(), row)
		return
	}
	v.predict.other()
}

// syncHold is how long what was predicted stays while a program says it is
// in the middle of an update (mode 2026): its row is then half done.
const syncHold = 50 * time.Millisecond

// updatePrediction works out what of the typing to show before the host has
// answered, after the screen was read.
func (v *termView) updatePrediction(gtx layout.Context) {
	if v.predict == nil {
		return
	}
	now := time.Now()
	if v.modes.syncing && v.early != nil && !v.predict.ended && now.Sub(v.earlyAt) < syncHold {
		gtx.Execute(op.InvalidateCmd{At: v.earlyAt.Add(syncHold)})
		return
	}
	v.early = nil
	row, line, ok := v.cursorRow()
	if !ok {
		v.predict.reset()
		return
	}
	v.predict.see(now, row)
	if at := v.predict.recheck(); !at.IsZero() {
		gtx.Execute(op.InvalidateCmd{At: at})
	}
	if v.noPredict {
		return
	}
	p := v.predict.show(row)
	if p == nil {
		return
	}
	v.early, v.earlyAt, v.earlyRow = p, now, int(v.cursor.ViewportY)
	// Drawn like the text it goes on from, on the ground that is there.
	like := line.cells[max(0, min(p.from, row.cursor)-1)]
	cells := append(v.earlyCells[:0], line.cells...)
	for i, r := range p.runes {
		c := termCell{span: 1, fg: like.fg, bg: cells[p.from+i].bg, style: like.style}
		if r != 0 {
			c.text = string(r)
		}
		cells[p.from+i] = c
	}
	v.earlyCells = cells
	if !v.earlyLine.valid || !slices.Equal(v.earlyLine.cells, cells) || v.earlyFont != v.font {
		v.earlyLine.cells = append(v.earlyLine.cells[:0], cells...)
		v.earlyFont = v.font
		v.drawRow(&v.earlyLine)
	}
}
