//go:build gui

package app

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"regexp"
	"strconv"
	"sync"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

// The window's icons are one set: Lucide's (https://lucide.dev, ISC
// licence, copyright Lucide Icons and Contributors), drawn from their path
// data on its 24-unit grid with round caps and joins, as Lucide draws them,
// and one stroke weight at every size.
//
// Lucide's licence:
//
//	ISC License
//
//	Copyright (c) 2026 Lucide Icons and Contributors
//
//	Permission to use, copy, modify, and/or distribute this software for any
//	purpose with or without fee is hereby granted, provided that the above
//	copyright notice and this permission notice appear in all copies.
//
//	THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
//	WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
//	MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
//	ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
//	WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
//	ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
//	OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.

type iconID int

const (
	icPlus iconID = iota
	icX
	icSearch
	icSettings
	icKeyboard
	icPencil
	icSidebar
	icMinimize
	icMaximize
	icRestore
	icSplitRight
	icSplitDown
	icZoomIn
	icClosePane
	icServer
	icSortRecent
	icSortName
	icStop
	icFolderPlus
	icChevronLeft
	icChevronRight
	icChevronDown
	icChevronUp
	icMonitor
	icPower
	icTakeOut
	icUpdate
	icRefresh
	icDownload
	icFolder
	icFile
	icArrowUp
	icTerminal
	icEye
	icFiles
	icPalette
	icBell
	icBranch
	icCheck
	icUndo
)

// lucideRect and lucideCircle are Lucide's <rect> and <circle> as path data.
func lucideRect(x, y, w, h, r float64) string {
	return fmt.Sprintf("M%g %gh%ga%g %g 0 0 1 %g %gv%ga%g %g 0 0 1 %g %gh%ga%g %g 0 0 1 %g %gv%ga%g %g 0 0 1 %g %gz",
		x+r, y, w-2*r, r, r, r, r, h-2*r, r, r, -r, r, -(w - 2*r), r, r, -r, -r, -(h - 2*r), r, r, r, -r)
}

func lucideCircle(cx, cy, r float64) string {
	return fmt.Sprintf("M%g %ga%g %g 0 1 0 %g 0a%g %g 0 1 0 %g 0z", cx+r, cy, r, r, -2*r, r, r, 2*r)
}

var iconSource = map[iconID][]string{
	icPlus:         {"M5 12h14", "M12 5v14"},
	icX:            {"M18 6 6 18", "m6 6 12 12"},
	icSearch:       {"m21 21-4.34-4.34", lucideCircle(11, 11, 8)},
	icSettings:     {"M12.22 2h-.44a2 2 0 0 0-2 2v.18a2 2 0 0 1-1 1.73l-.43.25a2 2 0 0 1-2 0l-.15-.08a2 2 0 0 0-2.73.73l-.22.38a2 2 0 0 0 .73 2.73l.15.1a2 2 0 0 1 1 1.72v.51a2 2 0 0 1-1 1.74l-.15.09a2 2 0 0 0-.73 2.73l.22.38a2 2 0 0 0 2.73.73l.15-.08a2 2 0 0 1 2 0l.43.25a2 2 0 0 1 1 1.73V20a2 2 0 0 0 2 2h.44a2 2 0 0 0 2-2v-.18a2 2 0 0 1 1-1.73l.43-.25a2 2 0 0 1 2 0l.15.08a2 2 0 0 0 2.73-.73l.22-.39a2 2 0 0 0-.73-2.73l-.15-.08a2 2 0 0 1-1-1.74v-.5a2 2 0 0 1 1-1.74l.15-.09a2 2 0 0 0 .73-2.73l-.22-.38a2 2 0 0 0-2.73-.73l-.15.08a2 2 0 0 1-2 0l-.43-.25a2 2 0 0 1-1-1.73V4a2 2 0 0 0-2-2z", lucideCircle(12, 12, 3)}, // settings (gear)
	icKeyboard:     {"M10 8h.01", "M12 12h.01", "M14 8h.01", "M16 12h.01", "M18 8h.01", "M6 8h.01", "M7 16h10", "M8 12h.01", lucideRect(2, 4, 20, 16, 2)},
	icPencil:       {"M21.174 6.812a1 1 0 0 0-3.986-3.987L3.842 16.174a2 2 0 0 0-.5.83l-1.321 4.352a.5.5 0 0 0 .623.622l4.353-1.32a2 2 0 0 0 .83-.497z", "m15 5 4 4"},
	icSidebar:      {lucideRect(3, 3, 18, 18, 2), "M9 3v18"},                                                 // panel-left
	icMinimize:     {"M5 12h14"},                                                                             // minus
	icMaximize:     {lucideRect(3, 3, 18, 18, 2)},                                                            // square
	icRestore:      {lucideRect(8, 8, 14, 14, 2), "M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"}, // copy
	icSplitRight:   {lucideRect(3, 3, 18, 18, 2), "M12 3v18"},                                                // columns-2
	icSplitDown:    {lucideRect(3, 3, 18, 18, 2), "M3 12h18"},                                                // rows-2
	icZoomIn:       {"M15 3h6v6", "m21 3-7 7", "m3 21 7-7", "M9 21H3v-6"},                                    // maximize-2
	icClosePane:    {lucideRect(3, 3, 18, 18, 2), "m15 9-6 6", "m9 9 6 6"},                                   // square-x
	icServer:       {lucideRect(2, 2, 20, 8, 2), lucideRect(2, 14, 20, 8, 2), "M6 6h.01", "M6 18h.01"},
	icSortRecent:   {lucideCircle(12, 12, 10), "M12 6v6l4 2"},             // clock
	icStop:         {lucideCircle(12, 12, 10), lucideRect(9, 9, 6, 6, 1)}, // circle-stop
	icFolderPlus:   {"M12 10v6", "M9 13h6", "M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"},
	icChevronLeft:  {"m15 18-6-6 6-6"},
	icChevronRight: {"m9 18 6-6-6-6"},
	icChevronDown:  {"m6 9 6 6 6-6"},
	icChevronUp:    {"m18 15-6-6-6 6"},
	icMonitor:      {lucideRect(2, 3, 20, 14, 2), "M8 21h8", "M12 17v4"},
	icPower:        {"M12 2v10", "M18.4 6.6a9 9 0 1 1-12.77.04"},
	icRefresh:      {"M21 12a9 9 0 1 1-9-9c2.52 0 4.93 1 6.74 2.74L21 8", "M21 3v5h-5"}, // rotate-cw
	icDownload:     {"M12 15V3", "M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4", "m7 10 5 5 5-5"},
	icFolder:       {"M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"},
	icFile:         {"M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z", "M14 2v4a2 2 0 0 0 2 2h4"},
	icArrowUp:      {"m5 12 7-7 7 7", "M12 19V5"},
	icTerminal:     {"m4 17 6-6-6-6", "M12 19h8"},
	icEye:          {"M2.062 12.348a1 1 0 0 1 0-.696 10.75 10.75 0 0 1 19.876 0 1 1 0 0 1 0 .696 10.75 10.75 0 0 1-19.876 0", lucideCircle(12, 12, 3)},
	icPalette: {
		"M12 22a1 1 0 0 1 0-20 10 9 0 0 1 10 9 5 5 0 0 1-5 5h-2.25a1.75 1.75 0 0 0-1.4 2.8l.3.4a1.75 1.75 0 0 1-1.4 2.8z",
		lucideCircle(13.5, 6.5, 0.5), lucideCircle(17.5, 10.5, 0.5), lucideCircle(6.5, 12.5, 0.5), lucideCircle(8.5, 7.5, 0.5),
	},
	icBell:     {"M10.268 21a2 2 0 0 0 3.464 0", "M3.262 15.326A1 1 0 0 0 4 17h16a1 1 0 0 0 .74-1.673C19.41 13.956 18 12.499 18 8A6 6 0 0 0 6 8c0 4.499-1.411 5.956-2.738 7.326"},
	icBranch:   {"M6 3v12", lucideCircle(18, 6, 3), lucideCircle(6, 18, 3), "M18 9a9 9 0 0 1-9 9"},
	icCheck:    {"M20 6 9 17l-5-5"},
	icUndo:     {"M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8", "M3 3v5h5"},                              // rotate-ccw
	icFiles:    {lucideRect(3, 3, 18, 18, 2), "M15 3v18"},                                                      // panel-right
	icUpdate:   {lucideCircle(12, 12, 10), "m16 12-4-4-4 4", "M12 16V8"},                                       // circle-arrow-up
	icTakeOut:  {lucideRect(3, 3, 18, 18, 2), "M15 3v18", "m8 9 3 3-3 3"},                                      // panel-right-close
	icSortName: {"m3 16 4 4 4-4", "M7 20V4", "M20 8h-5", "M15 10V6.5a2.5 2.5 0 0 1 5 0V10", "M15 14h5l-5 6h5"}, // arrow-down-a-z
}

// iconSeg is one drawing step on the 24-unit grid: a move, a line, a cubic
// curve or a close.
type iconSeg struct {
	op        byte // 'M', 'L', 'C', 'Z'
	p, c0, c1 f32.Point
}

var (
	iconOnce sync.Once
	iconSegs map[iconID][]iconSeg
)

// iconPath is an icon's drawing; the path data is checked by the tests.
func iconPath(id iconID) []iconSeg {
	iconOnce.Do(func() {
		iconSegs = make(map[iconID][]iconSeg, len(iconSource))
		for id, src := range iconSource {
			for _, d := range src {
				segs, _ := parseSVGPath(d)
				iconSegs[id] = append(iconSegs[id], segs...)
			}
		}
	})
	return iconSegs[id]
}

// iconShape is an icon as drawn at one size, in one colour.
type iconShape struct {
	id    iconID
	size  int
	width float32
	col   color.NRGBA
}

// drawnIcons are the icons drawn before. Gio keeps the outline of a stroke it
// has seen, if it comes from the same recording: made afresh each frame, the
// icons took a good part of drawing one.
var drawnIcons struct {
	sync.Mutex
	calls map[iconShape]op.CallOp
}

const drawnIconsLimit = 512

// drawIcon draws an icon centred on c, size pixels across.
func drawIcon(gtx layout.Context, id iconID, c image.Point, size int, col color.NRGBA) {
	if len(iconPath(id)) == 0 {
		return
	}
	k := iconShape{id, size, iconStroke(gtx), col}
	drawnIcons.Lock()
	call, ok := drawnIcons.calls[k]
	if !ok {
		if drawnIcons.calls == nil || len(drawnIcons.calls) >= drawnIconsLimit {
			drawnIcons.calls = make(map[iconShape]op.CallOp)
		}
		own := new(op.Ops)
		m := op.Record(own)
		strokeIcon(own, k)
		call = m.Stop()
		drawnIcons.calls[k] = call
	}
	drawnIcons.Unlock()
	defer op.Offset(c).Push(gtx.Ops).Pop()
	call.Add(gtx.Ops)
}

// strokeIcon draws an icon centred on the origin.
func strokeIcon(to *op.Ops, shape iconShape) {
	segs, size, col, width := iconPath(shape.id), shape.size, shape.col, shape.width
	k := float32(size) / 24
	o := f32.Pt(-float32(size)/2, -float32(size)/2)
	at := func(p f32.Point) f32.Point { return f32.Pt(o.X+p.X*k, o.Y+p.Y*k) }
	// Each stroke is filled on its own: Gio's stroker draws stray seams when
	// one path holds several.
	var p clip.Path
	open := false
	flush := func() {
		if open {
			paint.FillShape(to, col, clip.Stroke{Path: p.End(), Width: width}.Op())
			open = false
		}
	}
	for _, s := range segs {
		switch s.op {
		case 'M':
			flush()
			p.Begin(to)
			open = true
			p.MoveTo(at(s.p))
		case 'L':
			p.LineTo(at(s.p))
		case 'C':
			p.CubeTo(at(s.c0), at(s.c1), at(s.p))
		case 'Z':
			p.Close()
		}
	}
	flush()
}

// iconStroke is the one stroke weight of every icon.
func iconStroke(gtx layout.Context) float32 {
	return float32(math.Max(1, float64(gtx.Metric.PxPerDp)*1.5))
}

// Icon sizes: the window's buttons, and the small ones inside rows and fields.
func iconSize(gtx layout.Context) int      { return gtx.Dp(16) }
func iconSizeSmall(gtx layout.Context) int { return gtx.Dp(14) }

// fillCircle and strokeCircle draw a round dot at a fractional centre, so it
// is not lopsided as a whole-pixel ellipse can be.
func circlePath(gtx layout.Context, c f32.Point, r float32) clip.PathSpec {
	const k = 0.5522847498 // a quarter circle as a cubic
	var p clip.Path
	p.Begin(gtx.Ops)
	p.MoveTo(f32.Pt(c.X+r, c.Y))
	p.CubeTo(f32.Pt(c.X+r, c.Y+r*k), f32.Pt(c.X+r*k, c.Y+r), f32.Pt(c.X, c.Y+r))
	p.CubeTo(f32.Pt(c.X-r*k, c.Y+r), f32.Pt(c.X-r, c.Y+r*k), f32.Pt(c.X-r, c.Y))
	p.CubeTo(f32.Pt(c.X-r, c.Y-r*k), f32.Pt(c.X-r*k, c.Y-r), f32.Pt(c.X, c.Y-r))
	p.CubeTo(f32.Pt(c.X+r*k, c.Y-r), f32.Pt(c.X+r, c.Y-r*k), f32.Pt(c.X+r, c.Y))
	p.Close()
	return p.End()
}

func fillCircle(gtx layout.Context, c f32.Point, r float32, col color.NRGBA) {
	paint.FillShape(gtx.Ops, col, clip.Outline{Path: circlePath(gtx, c, r)}.Op())
}

func strokeCircle(gtx layout.Context, c f32.Point, r, width float32, col color.NRGBA) {
	paint.FillShape(gtx.Ops, col, clip.Stroke{Path: circlePath(gtx, c, r), Width: width}.Op())
}

// svgToken is a command letter or a number of SVG path data.
var svgToken = regexp.MustCompile(`[A-Za-z]|[-+]?(\d+\.?\d*|\.\d+)([eE][-+]?\d+)?`)

// svgArgs is how many numbers each command takes.
var svgArgs = map[byte]int{'m': 2, 'l': 2, 'h': 1, 'v': 1, 'c': 6, 'a': 7, 'z': 0}

// parseSVGPath reads SVG path data (M L H V C A Z and their relative forms,
// as Lucide uses them) into moves, lines and cubics.
func parseSVGPath(d string) ([]iconSeg, error) {
	toks := svgToken.FindAllString(d, -1)
	var segs []iconSeg
	var cur, start f32.Point
	var cmd byte
	for i := 0; i < len(toks); {
		if c := toks[i][0]; c|0x20 >= 'a' && c|0x20 <= 'z' {
			cmd, i = c, i+1
		}
		n, ok := svgArgs[cmd|0x20]
		if !ok || i+n > len(toks) {
			return segs, fmt.Errorf("bad path data at token %d of %q", i, d)
		}
		a, err := svgNumbers(toks[i:i+n], d)
		if err != nil {
			return segs, err
		}
		i += n
		var base f32.Point // what relative coordinates are from
		if cmd >= 'a' {
			base = cur
		}
		switch cmd | 0x20 {
		case 'm':
			cur = base.Add(f32.Pt(a[0], a[1]))
			start = cur
			segs = append(segs, iconSeg{op: 'M', p: cur})
			cmd -= 'm' - 'l' // further pairs are lines
		case 'l':
			cur = base.Add(f32.Pt(a[0], a[1]))
			segs = append(segs, iconSeg{op: 'L', p: cur})
		case 'h':
			cur.X = base.X + a[0]
			segs = append(segs, iconSeg{op: 'L', p: cur})
		case 'v':
			cur.Y = base.Y + a[0]
			segs = append(segs, iconSeg{op: 'L', p: cur})
		case 'c':
			to := base.Add(f32.Pt(a[4], a[5]))
			segs = append(segs, iconSeg{op: 'C', c0: base.Add(f32.Pt(a[0], a[1])), c1: base.Add(f32.Pt(a[2], a[3])), p: to})
			cur = to
		case 'a':
			to := base.Add(f32.Pt(a[5], a[6]))
			segs = append(segs, arcToCubics(cur, to, svgArc{a[0], a[1], a[2], a[3] != 0, a[4] != 0})...)
			cur = to
		case 'z':
			segs = append(segs, iconSeg{op: 'Z'})
			cur = start
		}
	}
	return segs, nil
}

// svgNumbers parses a command's numbers.
func svgNumbers(toks []string, d string) ([]float32, error) {
	a := make([]float32, len(toks))
	for k, t := range toks {
		f, err := strconv.ParseFloat(t, 32)
		if err != nil {
			return nil, fmt.Errorf("bad number %q in %q", t, d)
		}
		a[k] = float32(f)
	}
	return a, nil
}

// svgArc is an SVG arc's shape: its radii, its rotation in degrees, and
// which of the four arcs between two points it is.
type svgArc struct {
	rx, ry, rotDeg float32
	large, sweep   bool
}

// arcToCubics turns an SVG elliptical arc into cubic curves, after the SVG
// implementation notes (F.6.5): endpoint to centre form, then a cubic for
// each quarter turn or less.
func arcToCubics(p0, p1 f32.Point, arc svgArc) []iconSeg {
	rx, ry, large, sweep := arc.rx, arc.ry, arc.large, arc.sweep
	if p0 == p1 {
		return nil
	}
	if rx == 0 || ry == 0 {
		return []iconSeg{{op: 'L', p: p1}}
	}
	x0, y0, x1, y1 := float64(p0.X), float64(p0.Y), float64(p1.X), float64(p1.Y)
	a, b := math.Abs(float64(rx)), math.Abs(float64(ry))
	phi := float64(arc.rotDeg) * math.Pi / 180
	cos, sin := math.Cos(phi), math.Sin(phi)
	dx, dy := (x0-x1)/2, (y0-y1)/2
	xp, yp := cos*dx+sin*dy, -sin*dx+cos*dy
	if l := xp*xp/(a*a) + yp*yp/(b*b); l > 1 {
		a, b = a*math.Sqrt(l), b*math.Sqrt(l)
	}
	num := a*a*b*b - a*a*yp*yp - b*b*xp*xp
	den := a*a*yp*yp + b*b*xp*xp
	co := math.Sqrt(math.Max(0, num/den))
	if large == sweep {
		co = -co
	}
	cxp, cyp := co*a*yp/b, -co*b*xp/a
	cx := cos*cxp - sin*cyp + (x0+x1)/2
	cy := sin*cxp + cos*cyp + (y0+y1)/2
	angle := func(ux, uy, vx, vy float64) float64 {
		return math.Atan2(ux*vy-uy*vx, ux*vx+uy*vy)
	}
	t1 := angle(1, 0, (xp-cxp)/a, (yp-cyp)/b)
	dt := angle((xp-cxp)/a, (yp-cyp)/b, (-xp-cxp)/a, (-yp-cyp)/b)
	if !sweep && dt > 0 {
		dt -= 2 * math.Pi
	} else if sweep && dt < 0 {
		dt += 2 * math.Pi
	}
	n := int(math.Ceil(math.Abs(dt) / (math.Pi / 2)))
	step := dt / float64(n)
	k := 4.0 / 3 * math.Tan(step/4)
	pt := func(t float64) (float64, float64) {
		ex, ey := a*math.Cos(t), b*math.Sin(t)
		return cos*ex - sin*ey + cx, sin*ex + cos*ey + cy
	}
	deriv := func(t float64) (float64, float64) {
		ex, ey := -a*math.Sin(t), b*math.Cos(t)
		return cos*ex - sin*ey, sin*ex + cos*ey
	}
	segs := make([]iconSeg, 0, n)
	for j := range n {
		ta, tb := t1+float64(j)*step, t1+float64(j+1)*step
		ax, ay := pt(ta)
		bx, by := pt(tb)
		dax, day := deriv(ta)
		dbx, dby := deriv(tb)
		end := f32.Pt(float32(bx), float32(by))
		if j == n-1 {
			end = p1
		}
		segs = append(segs, iconSeg{
			op: 'C',
			c0: f32.Pt(float32(ax+k*dax), float32(ay+k*day)),
			c1: f32.Pt(float32(bx-k*dbx), float32(by-k*dby)),
			p:  end,
		})
	}
	return segs
}

// icon is a button's drawing of id at the buttons' size; iconSmall at the
// size of the small buttons in rows and fields.
func icon(id iconID) func(layout.Context, image.Point, color.NRGBA) {
	return func(gtx layout.Context, c image.Point, col color.NRGBA) { drawIcon(gtx, id, c, iconSize(gtx), col) }
}

func iconSmall(id iconID) func(layout.Context, image.Point, color.NRGBA) {
	return func(gtx layout.Context, c image.Point, col color.NRGBA) {
		drawIcon(gtx, id, c, iconSizeSmall(gtx), col)
	}
}
