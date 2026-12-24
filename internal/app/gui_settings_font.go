//go:build gui

package app

import (
	"image"
	"image/color"
	"image/draw"

	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

// The settings' list of fonts, each name with a few characters of the font,
// and the sample of the terminal over the page.

// termFontName is the terminal's font as the settings name it.
func (g *guiApp) termFontName() string {
	if env := termFontEnv(); env != "" {
		return env + " (LAM_GUI_FONT)"
	}
	if g.settings.GUIFont == "" {
		return bundledFontName
	}
	return g.settings.GUIFont
}

func (g *guiApp) chooseTermFont(name string) {
	if name == bundledFontName {
		name = ""
	}
	g.setTermFont(name)
}

// fontList is the monospaced fonts installed, with a sample of each.
type fontList struct {
	reading bool
	names   []string
	files   map[string]*fontFile // nil while it is read, or when it cannot be
	samples map[fontSampleKey]paint.ImageOp
	loading chan struct{} // how many are read at once
}

type fontSampleKey struct {
	name string
	px   float64
	col  color.NRGBA
}

// read lists the fonts, in the background, each time the settings open.
func (l *fontList) read(g *guiApp) {
	if l.reading || g.win == nil {
		return
	}
	l.reading = true
	go func() {
		names := monoFamilies()
		g.onUI(func() { l.reading, l.names = false, names })
		g.wake()
	}()
}

const fontSampleText = "Aa 0O 1lI {} =>"

// sample is a line of a font, false until it is read.
func (l *fontList) sample(g *guiApp, name string, px float64) (paint.ImageOp, bool) {
	k := fontSampleKey{name, px, g.th.TextDim}
	if img, ok := l.samples[k]; ok {
		return img, img != (paint.ImageOp{})
	}
	if l.files == nil {
		l.files, l.loading = map[string]*fontFile{}, make(chan struct{}, 2)
	}
	f, asked := l.files[name]
	if !asked {
		l.files[name] = nil
		go func() {
			l.loading <- struct{}{}
			files := [4]*fontFile{}
			if name == bundledFontName {
				files = jetBrainsMono()
			} else {
				files, _ = installedMono(name)
			}
			<-l.loading
			g.onUI(func() { l.files[name] = files[styleRegular] })
			g.wake()
		}()
	}
	if f == nil {
		return paint.ImageOp{}, false
	}
	if l.samples == nil || len(l.samples) > 512 {
		l.samples = map[fontSampleKey]paint.ImageOp{}
	}
	tf := newTermFontOf([4]*fontFile{styleRegular: f}, px, g.fb)
	defer tf.close()
	img := image.NewRGBA(image.Rect(0, 0, tf.cellW*len(fontSampleText), tf.cellH))
	src := image.NewUniform(k.col)
	for i, r := range fontSampleText {
		if m := tf.glyph(string(r), styleRegular, 1); m != nil && m.mask != nil {
			at := image.Pt(i*tf.cellW, 0).Add(m.off)
			draw.DrawMask(img, m.mask.Rect.Add(at), src, image.Point{}, m.mask, m.mask.Rect.Min, draw.Over)
		}
	}
	l.samples[k] = paint.NewImageOp(img)
	return l.samples[k], true
}

// layoutFont draws a font of the list.
func (d *settingsDialog) layoutFont(g *guiApp, gtx layout.Context, row settingRow, size image.Point) {
	cy, is := size.Y/2, iconSizeSmall(gtx)
	x := gtx.Dp(rowInset)
	if row.label == g.termFontName() {
		drawIcon(gtx, icCheck, image.Pt(x+is/2, cy), is, g.th.Accent)
	}
	x += is + gtx.Dp(sp2)
	room := size.X - x - gtx.Dp(rowInset)
	if img, ok := g.fontList.sample(g, row.label, float64(gtx.Sp(g.th.UISize))); ok {
		w := img.Size().X
		if room > w+gtx.Dp(120) {
			drawImage(gtx, img, image.Pt(size.X-gtx.Dp(rowInset)-w, cy-img.Size().Y/2))
			room -= w + gtx.Dp(sp3)
		}
	}
	g.drawTextMid(gtx, image.Pt(x, cy), g.th.SmallSize, font.Normal, g.th.Text, row.label, room)
}

func drawImage(gtx layout.Context, img paint.ImageOp, at image.Point) {
	if img == (paint.ImageOp{}) {
		return // a row with nothing in it
	}
	defer op.Offset(at).Push(gtx.Ops).Pop()
	defer clip.Rect{Max: img.Size()}.Push(gtx.Ops).Pop()
	img.Add(gtx.Ops)
	paint.PaintOp{}.Add(gtx.Ops)
}

// termSample is a few lines of a terminal in the colours and the font chosen.
type termSample struct {
	key   termSampleKey
	lines []termLine
}

type termSampleKey struct {
	font      *termFont
	bg, fg    color.NRGBA
	red       color.NRGBA
	ligatures bool
	cols      int
	gen       uint64
}

// samplePiece is text in one of the 16 colours, or -1 for the plain one.
type samplePiece struct {
	text  string
	color int
	style uint8
}

var sampleLines = [][]samplePiece{
	{{"~/projects/lam ", 4, styleBold}, {"main ", 5, 0}, {"❯ ", 2, 0}, {"git status", -1, 0}},
	{{"  modified: ", 1, 0}, {"window.go  ", 1, 0}, {"+42 ", 2, 0}, {"−7", 1, 0}},
	{{"func ", 5, 0}, {"ready", 4, 0}, {"(n ", -1, 0}, {"int", 3, 0}, {") ", -1, 0}, {"bool ", 3, 0}, {"{ ", -1, 0}, {"return ", 5, 0}, {"n >= 10 && n != 42", -1, 0}, {" } ", -1, 0}, {"// 0O 1lI", 8, styleItalic}},
}

func (s *termSample) font(g *guiApp, gtx layout.Context) *termFont {
	return g.sharedTermFont(float64(gtx.Metric.PxPerSp * g.fontSize()))
}

func (s *termSample) height(g *guiApp, gtx layout.Context) int {
	return len(sampleLines)*s.font(g, gtx).cellH + 2*gtx.Dp(sp3)
}

func (s *termSample) draw(g *guiApp, gtx layout.Context, r image.Rectangle) {
	r.Min.Y += gtx.Dp(sp1)
	r.Max.Y -= gtx.Dp(sp1)
	f := s.font(g, gtx)
	pad := gtx.Dp(sp3)
	k := termSampleKey{f, g.th.TermBg, g.th.TermFg, g.th.Palette16[1], !g.settings.NoLigatures, max(1, (r.Dx()-2*pad)/f.cellW), g.fb.gen.Load()}
	if k != s.key {
		s.key, s.lines = k, make([]termLine, len(sampleLines))
		v := &termView{th: &g.th, fb: g.fb, font: f, cols: k.cols, ligatures: k.ligatures}
		v.colors.Background.R, v.colors.Background.G, v.colors.Background.B = k.bg.R, k.bg.G, k.bg.B
		for i, pieces := range sampleLines {
			for _, p := range pieces {
				col := k.fg
				if p.color >= 0 {
					col = g.th.Palette16[p.color]
				}
				for _, ch := range p.text {
					if len(s.lines[i].cells) < k.cols {
						s.lines[i].cells = append(s.lines[i].cells, termCell{text: string(ch), span: 1, style: p.style, fg: col, bg: k.bg})
					}
				}
			}
			v.drawRow(&s.lines[i])
		}
	}
	g.surface(gtx, r, radMd, g.th.TermBg, g.th.Border)
	defer clip.UniformRRect(r, gtx.Dp(radMd)).Push(gtx.Ops).Pop()
	for i := range s.lines {
		drawImage(gtx, s.lines[i].op, image.Pt(r.Min.X+pad, r.Min.Y+(r.Dy()-len(s.lines)*f.cellH)/2+i*f.cellH))
	}
}
