//go:build gui

package app

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"sync"

	"gioui.org/f32"
	"gioui.org/layout"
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
	icMore
	icKeyboard
	icPencil
	icSidebar
	icMinimize
	icMaximize
	icRestore
	icSplitRight
	icSplitDown
	icZoomIn
	icZoomOut
	icClosePane
	icServer
	icByState
	icByProject
	icCheck
	icStop
	icFolderPlus
	icChevronLeft
	icChevronRight
	icChevronDown
	icMonitor
	icPower
	icTakeOut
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
	icMore:         {lucideCircle(12, 12, 1), lucideCircle(19, 12, 1), lucideCircle(5, 12, 1)},                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                         // ellipsis
	icKeyboard:     {"M10 8h.01", "M12 12h.01", "M14 8h.01", "M16 12h.01", "M18 8h.01", "M6 8h.01", "M7 16h10", "M8 12h.01", lucideRect(2, 4, 20, 16, 2)},
	icPencil:       {"M21.174 6.812a1 1 0 0 0-3.986-3.987L3.842 16.174a2 2 0 0 0-.5.83l-1.321 4.352a.5.5 0 0 0 .623.622l4.353-1.32a2 2 0 0 0 .83-.497z", "m15 5 4 4"},
	icSidebar:      {lucideRect(3, 3, 18, 18, 2), "M9 3v18"},                                                 // panel-left
	icMinimize:     {"M5 12h14"},                                                                             // minus
	icMaximize:     {lucideRect(3, 3, 18, 18, 2)},                                                            // square
	icRestore:      {lucideRect(8, 8, 14, 14, 2), "M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"}, // copy
	icSplitRight:   {lucideRect(3, 3, 18, 18, 2), "M12 3v18"},                                                // columns-2
	icSplitDown:    {lucideRect(3, 3, 18, 18, 2), "M3 12h18"},                                                // rows-2
	icZoomIn:       {"M15 3h6v6", "m21 3-7 7", "m3 21 7-7", "M9 21H3v-6"},                                    // maximize-2
	icZoomOut:      {"m14 10 7-7", "M20 10h-6V4", "m3 21 7-7", "M4 14h6v6"},                                  // minimize-2
	icClosePane:    {lucideRect(3, 3, 18, 18, 2), "m15 9-6 6", "m9 9 6 6"},                                   // square-x
	icServer:       {lucideRect(2, 2, 20, 8, 2), lucideRect(2, 14, 20, 8, 2), "M6 6h.01", "M6 18h.01"},
	icByState:      {"M2 5h20", "M6 12h12", "M9 19h6"}, // list-filter
	icCheck:        {"M20 6 9 17l-5-5"},
	icStop:         {lucideCircle(12, 12, 10), lucideRect(9, 9, 6, 6, 1)}, // circle-stop
	icFolderPlus:   {"M12 10v6", "M9 13h6", "M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"},
	icChevronLeft:  {"m15 18-6-6 6-6"},
	icChevronRight: {"m9 18 6-6-6-6"},
	icChevronDown:  {"m6 9 6 6 6-6"},
	icMonitor:      {lucideRect(2, 3, 20, 14, 2), "M8 21h8", "M12 17v4"},
	icPower:        {"M12 2v10", "M18.4 6.6a9 9 0 1 1-12.77.04"},
	icTakeOut:      {lucideRect(3, 3, 18, 18, 2), "M15 3v18", "m8 9 3 3-3 3"},                                                                  // panel-right-close
	icByProject:    {"M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"}, // folder
}

// iconSeg is one drawing step on the 24-unit grid: a move, a line, a cubic
// curve or a close.
type iconSeg struct {
	op        byte // 'M', 'L', 'C', 'Z'
	p, c0, c1 f32.Point
}

var (
	iconOnce  sync.Once
	iconSegs  map[iconID][]iconSeg
	iconError error
)

func iconPath(id iconID) []iconSeg {
	iconOnce.Do(func() {
		iconSegs = map[iconID][]iconSeg{}
		for id, src := range iconSource {
			for _, d := range src {
				segs, err := parseSVGPath(d)
				if err != nil && iconError == nil {
					iconError = fmt.Errorf("icon %d: %w", id, err)
				}
				iconSegs[id] = append(iconSegs[id], segs...)
			}
		}
	})
	return iconSegs[id]
}

// drawIcon draws an icon centred on c, size pixels across.
func drawIcon(gtx layout.Context, id iconID, c image.Point, size int, col color.NRGBA) {
	segs := iconPath(id)
	if len(segs) == 0 {
		return
	}
	k := float32(size) / 24
	o := f32.Pt(float32(c.X)-float32(size)/2, float32(c.Y)-float32(size)/2)
	at := func(p f32.Point) f32.Point { return f32.Pt(o.X+p.X*k, o.Y+p.Y*k) }
	// Each stroke is filled on its own: Gio's stroker draws stray seams when
	// one path holds several.
	width := iconStroke(gtx)
	var p clip.Path
	open := false
	flush := func() {
		if open {
			paint.FillShape(gtx.Ops, col, clip.Stroke{Path: p.End(), Width: width}.Op())
			open = false
		}
	}
	for _, s := range segs {
		switch s.op {
		case 'M':
			flush()
			p.Begin(gtx.Ops)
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

// parseSVGPath reads SVG path data (M L H V C A Z and their relative forms,
// as Lucide uses them) into moves, lines and cubics.
func parseSVGPath(d string) ([]iconSeg, error) {
	var segs []iconSeg
	var cur, start f32.Point
	i := 0
	skip := func() {
		for i < len(d) && (d[i] == ' ' || d[i] == ',' || d[i] == '\n' || d[i] == '\t') {
			i++
		}
	}
	num := func() (float32, error) {
		skip()
		j := i
		if j < len(d) && (d[j] == '-' || d[j] == '+') {
			j++
		}
		dot := false
		for j < len(d) && (d[j] >= '0' && d[j] <= '9' || d[j] == '.' && !dot) {
			if d[j] == '.' {
				dot = true
			}
			j++
		}
		if j < len(d) && (d[j] == 'e' || d[j] == 'E') {
			j++
			if j < len(d) && (d[j] == '-' || d[j] == '+') {
				j++
			}
			for j < len(d) && d[j] >= '0' && d[j] <= '9' {
				j++
			}
		}
		var f float64
		if _, err := fmt.Sscan(d[i:j], &f); err != nil {
			return 0, fmt.Errorf("bad number at %d in %q", i, d)
		}
		i = j
		return float32(f), nil
	}
	flag := func() (bool, error) {
		skip()
		if i < len(d) && (d[i] == '0' || d[i] == '1') {
			i++
			return d[i-1] == '1', nil
		}
		return false, fmt.Errorf("bad flag at %d in %q", i, d)
	}
	var cmd byte
	for {
		skip()
		if i >= len(d) {
			return segs, nil
		}
		if c := d[i]; c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
			cmd = c
			i++
		} else if cmd == 0 {
			return segs, fmt.Errorf("no command in %q", d)
		}
		rel := cmd >= 'a'
		off := func(p f32.Point) f32.Point {
			if rel {
				return p.Add(cur)
			}
			return p
		}
		var err error
		pt := func() f32.Point {
			x, e1 := num()
			y, e2 := num()
			if e1 != nil {
				err = e1
			} else if e2 != nil {
				err = e2
			}
			return f32.Pt(x, y)
		}
		switch cmd | 0x20 {
		case 'm':
			cur = off(pt())
			start = cur
			segs = append(segs, iconSeg{op: 'M', p: cur})
			if cmd == 'm' { // further pairs are lines
				cmd = 'l'
			} else {
				cmd = 'L'
			}
		case 'l':
			cur = off(pt())
			segs = append(segs, iconSeg{op: 'L', p: cur})
		case 'h':
			var x float32
			x, err = num()
			if rel {
				x += cur.X
			}
			cur.X = x
			segs = append(segs, iconSeg{op: 'L', p: cur})
		case 'v':
			var y float32
			y, err = num()
			if rel {
				y += cur.Y
			}
			cur.Y = y
			segs = append(segs, iconSeg{op: 'L', p: cur})
		case 'c':
			c0, c1 := off(pt()), off(pt())
			cur = off(pt())
			segs = append(segs, iconSeg{op: 'C', c0: c0, c1: c1, p: cur})
		case 'a':
			rx, e1 := num()
			ry, e2 := num()
			rot, e3 := num()
			large, e4 := flag()
			sweep, e5 := flag()
			for _, e := range []error{e1, e2, e3, e4, e5} {
				if e != nil && err == nil {
					err = e
				}
			}
			to := off(pt())
			segs = append(segs, arcToCubics(cur, to, rx, ry, rot, large, sweep)...)
			cur = to
		case 'z':
			segs = append(segs, iconSeg{op: 'Z'})
			cur = start
		default:
			return segs, fmt.Errorf("command %c not supported", cmd)
		}
		if err != nil {
			return segs, err
		}
	}
}

// arcToCubics turns an SVG elliptical arc into cubic curves, after the SVG
// implementation notes (F.6.5): endpoint to centre form, then a cubic for
// each quarter turn or less.
func arcToCubics(p0, p1 f32.Point, rx, ry, rotDeg float32, large, sweep bool) []iconSeg {
	if p0 == p1 {
		return nil
	}
	if rx == 0 || ry == 0 {
		return []iconSeg{{op: 'L', p: p1}}
	}
	x0, y0, x1, y1 := float64(p0.X), float64(p0.Y), float64(p1.X), float64(p1.Y)
	a, b := math.Abs(float64(rx)), math.Abs(float64(ry))
	phi := float64(rotDeg) * math.Pi / 180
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
	for j := 0; j < n; j++ {
		ta, tb := t1+float64(j)*step, t1+float64(j+1)*step
		ax, ay := pt(ta)
		bx, by := pt(tb)
		dax, day := deriv(ta)
		dbx, dby := deriv(tb)
		end := f32.Pt(float32(bx), float32(by))
		if j == n-1 {
			end = p1
		}
		segs = append(segs, iconSeg{op: 'C',
			c0: f32.Pt(float32(ax+k*dax), float32(ay+k*day)),
			c1: f32.Pt(float32(bx-k*dbx), float32(by-k*dby)),
			p:  end})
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

// iconTiny is for the close button on a host tab.
func iconTiny(id iconID) func(layout.Context, image.Point, color.NRGBA) {
	return func(gtx layout.Context, c image.Point, col color.NRGBA) { drawIcon(gtx, id, c, gtx.Dp(12), col) }
}
