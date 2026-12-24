//go:build gui

package app

import (
	"bytes"
	"context"
	"embed"
	"image"
	"image/draw"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	fontapi "github.com/go-text/typesetting/font"
	gotext "github.com/go-text/typesetting/font/opentype"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

// The terminal is drawn the way terminal emulators draw it: every glyph is
// rasterized once on the CPU, hinted and aligned to the pixel grid, cached as
// a coverage mask, and stamped into row images. Vector text on the GPU is both
// slower for a full screen of glyphs and blurry at terminal sizes.

const (
	styleRegular = iota
	styleBold
	styleItalic
	styleBoldItalic
)

// The terminal's font is JetBrains Mono, the same on every machine (the
// SIL Open Font License is in fonts/). LAM_GUI_FONT names another.
//
//go:embed fonts/JetBrainsMono-*.ttf fonts/LICENSE-JetBrainsMono.txt fonts/STIXTwoMath-Regular.otf fonts/LICENSE-STIXTwoMath.txt
var bundledFonts embed.FS

// desktopFont is the font the desktop is set to use for the interface:
// GNOME's and KDE's settings, as their own applications read them.
func desktopFont() string {
	if runtime.GOOS != "linux" && runtime.GOOS != "freebsd" {
		return ""
	}
	if f := gnomeFont("font-name"); f != "" {
		return f
	}
	return kdeFont("font=")
}

// gnomeFont is a GNOME font setting without its size: 'Noto Sans Mono 10'
// is Noto Sans Mono.
func gnomeFont(key string) string {
	out, err := fontTool("gsettings", "get", "org.gnome.desktop.interface", key)
	if err != nil {
		return ""
	}
	v := strings.Trim(strings.TrimSpace(string(out)), "'")
	if i := strings.LastIndexByte(v, ' '); i > 0 {
		if _, err := strconv.ParseFloat(v[i+1:], 64); err == nil {
			return strings.TrimSpace(v[:i])
		}
	}
	return v
}

// kdeFont reads ~/.config/kdeglobals: [General] fixed=Hack,10,... and font=...
func kdeFont(want string) string {
	home, _ := os.UserHomeDir()
	data, err := os.ReadFile(filepath.Join(home, ".config", "kdeglobals"))
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if after, ok := strings.CutPrefix(line, want); ok {
			if family, _, ok := strings.Cut(after, ","); ok {
				return family
			}
		}
	}
	return ""
}

// macFallbackFonts cover what the terminal fonts lack: CJK and symbols.
var macFallbackFonts = []string{
	"/System/Library/Fonts/Hiragino Sans GB.ttc",
	"/System/Library/Fonts/ヒラギノ角ゴシック W3.ttc",
	"/System/Library/Fonts/AppleSDGothicNeo.ttc",
	"/System/Library/Fonts/Apple Symbols.ttf",
	"/System/Library/Fonts/Supplemental/Arial Unicode.ttf",
	"/System/Library/Fonts/STHeiti Light.ttc",
}

// fontFile is a parsed font file, shared by every size.
type fontFile struct {
	f     *sfnt.Font
	path  string
	index int    // within a collection
	data  []byte // in-memory font bytes for bundled fonts
	shape shapeFace
}

var (
	fontFilesMu sync.Mutex
	fontFiles   = map[string]*fontFile{}
)

func loadFontFile(path string, index int) *fontFile {
	key := path + "#" + strconv.Itoa(index)
	fontFilesMu.Lock()
	defer fontFilesMu.Unlock()
	if f, ok := fontFiles[key]; ok {
		return f
	}
	ff := parseFontFile(path, index)
	fontFiles[key] = ff // nil remembers a file that does not parse
	return ff
}

// parseFontFile reads a font file, or the font at index in a collection. In
// fontconfig's numbers what is over 16 bits is a variable font's named style.
func parseFontFile(path string, index int) *fontFile {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	ff := &fontFile{path: path, index: index}
	var f *sfnt.Font
	if c, cerr := opentype.ParseCollection(data); cerr == nil && index&0xffff < c.NumFonts() {
		f, err = c.Font(index & 0xffff)
	} else {
		f, err = opentype.Parse(data)
	}
	if err == nil {
		ff.f = f
		return ff
	}
	// x/image does not read the outlines of variable CJK fonts (CFF2), as
	// Fedora has them; FreeType does.
	if haveFreeType && readableFont(data, index) != nil {
		return ff
	}
	return nil
}

// readableFont is the font at index of a file as go-text reads it, nil when
// it is none.
func readableFont(data []byte, index int) *fontapi.Face {
	lds, err := gotext.NewLoaders(bytes.NewReader(data))
	if err != nil || index&0xffff >= len(lds) {
		return nil
	}
	f, err := fontapi.NewFont(lds[index&0xffff])
	if err != nil {
		return nil
	}
	return fontapi.NewFace(f)
}

// covers reports whether the font has r. Any goroutine may ask.
func (f *fontFile) covers(r rune) bool {
	if f.f != nil {
		var buf sfnt.Buffer
		g, err := f.f.GlyphIndex(&buf, r)
		return err == nil && g != 0
	}
	face := f.shaped()
	if face == nil {
		return false
	}
	g, ok := face.Font.NominalGlyph(r)
	return ok && g != 0
}

// bundledFont is one of the fonts built into lam.
func bundledFont(name string) *fontFile {
	data, err := bundledFonts.ReadFile("fonts/" + name)
	if err != nil {
		return nil
	}
	f, err := opentype.Parse(data)
	if err != nil {
		return nil
	}
	return &fontFile{f: f, path: "lam:" + name, data: data}
}

// jetBrainsMono is the bundled terminal font in each style, parsed once.
var jetBrainsMono = sync.OnceValue(func() [4]*fontFile {
	var files [4]*fontFile
	for s, n := range [4]string{"Regular", "Bold", "Italic", "BoldItalic"} {
		files[s] = bundledFont("JetBrainsMono-" + n + ".ttf")
	}
	return files
})

// fontToolTimeout bounds the helpers the window asks for fonts and settings: a
// hung dconf or fontconfig must not stall the window or pile up processes.
const fontToolTimeout = 5 * time.Second

// fontLookupWorkers is how many characters are looked up at once, each with
// up to two fc-match processes; fontLookupsWaiting is how many wait.
const (
	fontLookupWorkers  = 3
	fontLookupsWaiting = 256
)

func fontTool(name string, args ...string) ([]byte, error) {
	return cachedFontTool(name, args...)
}

func runFontTool(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), fontToolTimeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output()
}

// fcMatch asks fontconfig for the file of a pattern.
func fcMatch(pattern string) (path string, index int, family string) {
	if runtime.GOOS != "linux" && runtime.GOOS != "freebsd" {
		return "", 0, ""
	}
	out, err := fontTool("fc-match", "-f", "%{file}\n%{index}\n%{family}", pattern)
	if err != nil {
		return "", 0, ""
	}
	parts := strings.SplitN(string(out), "\n", 3)
	if len(parts) < 3 {
		return "", 0, ""
	}
	index, _ = strconv.Atoi(parts[1])
	return parts[0], index, parts[2]
}

// fcFind is fontconfig's file for family, unless fontconfig gave another
// family in its place; generic, such as "monospace", takes whatever it gives.
func fcFind(family, generic string) (path string, index int) {
	path, index, got := fcMatch(family)
	if family != generic && !strings.HasPrefix(strings.ToLower(got), strings.ToLower(family)) {
		return "", 0
	}
	return path, index
}

// monoFiles finds the regular, bold, italic and bold italic files of the
// terminal font. A missing style is nil and is synthesized from regular.
// family is the one chosen in the settings, "" for the bundled font.
func monoFiles(family string) [4]*fontFile {
	// LAM_GUI_FONT is the path of a font file or the name of an installed family.
	if env := termFontEnv(); env != "" {
		if f := loadFontFile(env, 0); f != nil {
			return [4]*fontFile{styleRegular: f}
		}
		family = env
	}
	if family != "" {
		if files, ok := installedMono(family); ok {
			return files
		}
	}
	return jetBrainsMono()
}

func termFontEnv() string { return strings.TrimSpace(os.Getenv("LAM_GUI_FONT")) }

// fcMonoFiles is a monospace family's files in each style, if it is installed.
func fcMonoFiles(family string) ([4]*fontFile, bool) {
	var files [4]*fontFile
	path, index := fcFind(family, "monospace")
	if path == "" {
		return files, false
	}
	if files[styleRegular] = loadFontFile(path, index); files[styleRegular] == nil {
		return files, false
	}
	styles := [4]string{"", ":weight=bold", ":slant=italic", ":weight=bold:slant=italic"}
	for s := styleBold; s <= styleBoldItalic; s++ {
		if p, i, _ := fcMatch(family + styles[s]); p != "" && p != path {
			files[s] = loadFontFile(p, i)
		}
	}
	return files, true
}

// uiFontFiles are the interface font's weights: the desktop's sans serif.
func uiFontFiles() [][]byte {
	if runtime.GOOS == "darwin" {
		// San Francisco, the system font.
		for _, p := range []string{"/System/Library/Fonts/SFNS.ttf", "/System/Library/Fonts/SFNSText.ttf"} {
			if data, err := os.ReadFile(p); err == nil {
				return [][]byte{data}
			}
		}
	}
	families := []string{"sans-serif"}
	if f := desktopFont(); f != "" {
		families = append([]string{f}, families...)
	}
	for _, family := range families {
		if files := fcWeights(family); len(files) > 0 {
			return files
		}
	}
	if runtime.GOOS == "android" {
		if data, err := os.ReadFile("/system/fonts/Roboto-Regular.ttf"); err == nil {
			return [][]byte{data}
		}
	}
	return nil
}

// fcWeights reads the files of a sans serif family's weights, if it is installed.
func fcWeights(family string) [][]byte {
	if path, _ := fcFind(family, "sans-serif"); path == "" {
		return nil
	}
	var files [][]byte
	seen := map[string]bool{}
	for _, w := range []string{"", ":weight=medium", ":weight=semibold", ":weight=bold"} {
		p, _, _ := fcMatch(family + w)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if data, err := os.ReadFile(p); err == nil {
			files = append(files, data)
		}
	}
	return files
}

// glyphKey identifies a cached glyph mask.
type glyphKey struct {
	text  string
	style uint8
	span  uint8 // cells the glyph covers
}

// glyphMask is a glyph's coverage, positioned relative to its cell's top left.
type glyphMask struct {
	mask *image.Alpha
	off  image.Point
	img  *image.RGBA // a picture, drawn as it is, in place of the mask
}

// glyphFace is a font file at one size: FreeType's where it is available,
// hinted as the desktop hints its own text, else x/image's.
type glyphFace interface {
	has(r rune) bool
	advance(r rune) (float64, bool) // in pixels
	// draw renders r with its origin at (x, baseline) into dst, combining
	// with what is there, and reports whether the font has it.
	draw(dst *image.Alpha, r rune, x, baseline int) bool
	// drawIndex is draw for a glyph by its number in the font.
	drawIndex(dst *image.Alpha, gid uint32, x, baseline int) bool
	metrics() (ascent, descent int)
	close()
}

// openFace opens f at px pixels; bold and italic ask for them to be
// synthesized (a variable font moves its weight axis instead).
func openFace(f *fontFile, px float64, bold, italic bool) glyphFace {
	if face := openFTFace(f, px, bold, italic); face != nil {
		return face
	}
	if f.f == nil {
		return nil
	}
	face, err := opentype.NewFace(f.f, &opentype.FaceOptions{Size: px, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return nil
	}
	return &xFace{f: f.f, face: face, px: px, bold: bold, italic: italic, thin: max(1, int(math.Round(px/14)))}
}

// xFace draws with x/image, which does not hint. Unhinted text on a dark
// background looks thinner than the same font in other terminals, so its
// coverage is lifted slightly.
type xFace struct {
	f            *sfnt.Font
	face         font.Face
	px           float64
	buf          sfnt.Buffer
	bold, italic bool
	thin         int
}

var xGamma = func() (t [256]uint8) {
	for i := range t {
		t[i] = uint8(math.Round(255 * math.Pow(float64(i)/255, 0.8)))
	}
	return t
}()

func (x *xFace) close() { x.face.Close() }

func (x *xFace) has(r rune) bool {
	i, err := x.f.GlyphIndex(&x.buf, r)
	return err == nil && i != 0
}

func (x *xFace) advance(r rune) (float64, bool) {
	a, ok := x.face.GlyphAdvance(r)
	return float64(a) / 64, ok
}

func (x *xFace) metrics() (ascent, descent int) {
	m := x.face.Metrics()
	return m.Ascent.Ceil(), m.Descent.Ceil()
}

func (x *xFace) draw(dst *image.Alpha, r rune, at, baseline int) bool {
	if !x.has(r) {
		return false
	}
	dr, mask, mp, _, ok := x.face.Glyph(fixed.P(at, baseline), r)
	if !ok {
		return false
	}
	g := image.NewAlpha(dst.Rect)
	draw.Draw(g, dr, mask, mp, draw.Src)
	x.finish(dst, g, baseline)
	return true
}

func (x *xFace) drawIndex(dst *image.Alpha, gid uint32, at, baseline int) bool {
	segs, err := x.f.LoadGlyph(&x.buf, sfnt.GlyphIndex(gid), fixed.Int26_6(x.px*64), nil)
	if err != nil {
		return false
	}
	z := vector.NewRasterizer(dst.Rect.Dx(), dst.Rect.Dy())
	pt := func(p fixed.Point26_6) (float32, float32) {
		return float32(at) + float32(p.X)/64, float32(baseline) + float32(p.Y)/64
	}
	for _, s := range segs {
		ax, ay := pt(s.Args[0])
		bx, by := pt(s.Args[1])
		cx, cy := pt(s.Args[2])
		switch s.Op {
		case sfnt.SegmentOpMoveTo:
			z.ClosePath()
			z.MoveTo(ax, ay)
		case sfnt.SegmentOpLineTo:
			z.LineTo(ax, ay)
		case sfnt.SegmentOpQuadTo:
			z.QuadTo(ax, ay, bx, by)
		case sfnt.SegmentOpCubeTo:
			z.CubeTo(ax, ay, bx, by, cx, cy)
		}
	}
	z.ClosePath()
	g := image.NewAlpha(dst.Rect)
	z.Draw(g, g.Rect, image.Opaque, image.Point{})
	x.finish(dst, g, baseline)
	return true
}

// finish gives a glyph's coverage the style asked for and adds it to dst.
func (x *xFace) finish(dst, g *image.Alpha, baseline int) {
	if x.bold { // smeared sideways by a line's width
		for y := range g.Rect.Dy() {
			row := g.Pix[y*g.Stride : y*g.Stride+g.Rect.Dx()]
			for i := len(row) - 1; i >= x.thin; i-- {
				row[i] = max(row[i], row[i-x.thin])
			}
		}
	}
	if x.italic {
		g = slant(g, baseline)
	}
	for i, a := range g.Pix {
		g.Pix[i] = xGamma[a]
	}
	draw.DrawMask(dst, dst.Rect, image.Opaque, image.Point{}, g, image.Point{}, draw.Over)
}

// termFont is the terminal font at one pixel size, with its glyph cache.
type termFont struct {
	px                     float64
	faces                  [4]glyphFace
	cellW, cellH, baseline int
	thin                   int // line thickness for underlines and box drawing
	glyphs                 map[glyphKey]*glyphMask
	fallback               *fallbackFonts
	fallbackFaces          map[faceKey]glyphFace
	files                  [4]*fontFile // the file each face is of
	ligatures              map[glyphKey]*glyphMask
}

type faceKey struct {
	f     *fontFile
	px    float64
	style uint8
}

// termFontFiles are the files of the terminal's font: the family chosen in
// the settings, read once.
var termFontFiles struct {
	sync.Mutex
	family string
	read   bool
	files  [4]*fontFile
}

func termFonts() [4]*fontFile {
	termFontFiles.Lock()
	defer termFontFiles.Unlock()
	if !termFontFiles.read {
		termFontFiles.files, termFontFiles.read = monoFiles(termFontFiles.family), true
	}
	return termFontFiles.files
}

// useTermFont makes family the terminal's font for the termFonts made from
// now on. Reading it takes a moment.
func useTermFont(family string) {
	files := monoFiles(family)
	termFontFiles.Lock()
	defer termFontFiles.Unlock()
	termFontFiles.family, termFontFiles.files, termFontFiles.read = family, files, true
}

func newTermFont(px float64, fallback *fallbackFonts) *termFont {
	return newTermFontOf(termFonts(), px, fallback)
}

func newTermFontOf(files [4]*fontFile, px float64, fallback *fallbackFonts) *termFont {
	t := &termFont{px: px, glyphs: map[glyphKey]*glyphMask{}, ligatures: map[glyphKey]*glyphMask{}, fallback: fallback, fallbackFaces: map[faceKey]glyphFace{}}
	for s := range files {
		// A missing style is synthesized from the nearest one there is.
		f, bold, italic := files[s], false, false
		switch {
		case f != nil:
		case s == styleBoldItalic && files[styleBold] != nil:
			f, italic = files[styleBold], true
		case s == styleBoldItalic && files[styleItalic] != nil:
			f, bold = files[styleItalic], true
		default:
			f, bold, italic = files[styleRegular], s&styleBold != 0, s&styleItalic != 0
		}
		if t.faces[s] = openFace(f, px, bold, italic); t.faces[s] == nil {
			f = jetBrainsMono()[styleRegular]
			t.faces[s] = openFace(f, px, bold, italic)
		}
		t.files[s] = f
	}
	t.thin = max(1, int(math.Round(px/14)))
	adv, ok := t.faces[styleRegular].advance('M')
	if !ok {
		adv = px * 0.6
	}
	asc, desc := t.faces[styleRegular].metrics()
	t.cellW = max(1, int(math.Round(adv)))
	t.cellH = max(asc+desc, int(math.Ceil(px*1.2)))
	t.baseline = asc + (t.cellH-asc-desc)/2
	return t
}

func (t *termFont) close() {
	for _, f := range t.faces {
		f.close()
	}
	for _, f := range t.fallbackFaces {
		f.close()
	}
}

// fallbackFace is a fallback font at px pixels, in a style.
func (t *termFont) fallbackFace(f *fontFile, px float64, style uint8) glyphFace {
	k := faceKey{f, math.Round(px*4) / 4, style}
	if face, ok := t.fallbackFaces[k]; ok {
		return face
	}
	if len(t.fallbackFaces) >= 64 {
		for _, old := range t.fallbackFaces {
			old.close()
		}
		clear(t.fallbackFaces)
	}
	face := openFace(f, k.px, style&styleBold != 0, style&styleItalic != 0)
	if face != nil {
		t.fallbackFaces[k] = face
	}
	return face
}

// glyph returns the mask for a grapheme in a style, rasterizing it on first
// use. It returns nil for blank text.
func (t *termFont) glyph(text string, style uint8, span int) *glyphMask {
	k := glyphKey{text, style, uint8(span)}
	if g, ok := t.glyphs[k]; ok {
		return g
	}
	if len(t.glyphs) >= 16384 { // a program printing endless unique text; masks come back on demand
		clear(t.glyphs)
	}
	g := t.rasterize(text, style, span)
	t.glyphs[k] = g
	return g
}

// rasterize draws a grapheme from the terminal font, or from the fallback
// font that has it.
func (t *termFont) rasterize(text string, style uint8, span int) *glyphMask {
	runes := []rune(text)
	if len(runes) == 0 || (len(runes) == 1 && runes[0] == ' ') {
		return nil
	}
	w, h := t.cellW*span, t.cellH
	if m := boxGlyph(runes[0], w, h, t.thin); m != nil {
		return &glyphMask{mask: m}
	}
	if span == 2 && isEmoji(text) {
		if g := t.emoji(text, w, h); g != nil {
			return g
		}
	}
	baseFace := t.faces[style]
	if !baseFace.has(runes[0]) {
		if baseFace = t.fallbackFor(runes[0], w, style); baseFace == nil {
			return nil
		}
	}
	// Room for glyphs that overhang their cell, such as italics.
	pad := t.cellW / 2
	dst := image.NewAlpha(image.Rect(0, 0, w+2*pad, h))
	drawn := false
	x := float64(pad)
	for i, r := range runes {
		if i > 0 {
			if r == 0x200d {
				break // joiners: the base glyph stands in
			}
			if r >= 0xfe00 && r <= 0xfe0f {
				continue // variation selectors: skip so trailing marks (e.g. U+20E3) still draw
			}
		}
		face := baseFace
		if i > 0 && !face.has(r) {
			if fb := t.fallbackFor(r, w, style); fb != nil {
				face = fb
			} else {
				continue
			}
		}
		combining := unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r)
		drawX := int(math.Round(x))
		if i > 0 && combining {
			drawX = pad
		}
		if face.draw(dst, r, drawX, t.baseline) {
			drawn = true
			if !combining {
				if adv, ok := face.advance(r); ok && adv > 0 {
					x += adv
				}
			}
		}
	}
	if !drawn {
		return nil
	}
	ink := alphaBounds(dst)
	if ink.Empty() {
		return nil
	}
	// SubImage keeps the origin, including ink that overhangs its cell.
	dst.Pix = dst.Pix[dst.PixOffset(ink.Min.X, ink.Min.Y):]
	dst.Rect = ink
	return &glyphMask{mask: dst, off: image.Pt(-pad, 0)}
}

// emoji is text as a colour picture in the middle of its cells, nil when
// there is no font for it, or not yet.
func (t *termFont) emoji(text string, w, h int) *glyphMask {
	f := t.fallback.emojiFont()
	if f == nil {
		return nil
	}
	size := min(w, h)
	img := f.picture(text, size)
	if img == nil {
		return nil
	}
	return &glyphMask{img: img, off: image.Pt((w-size)/2, (h-size)/2)}
}

func alphaBounds(mask *image.Alpha) image.Rectangle {
	rect := mask.Rect
	bounds := image.Rectangle{Min: rect.Max, Max: rect.Min}
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		i := mask.PixOffset(rect.Min.X, y)
		for x, alpha := range mask.Pix[i : i+rect.Dx()] {
			if alpha == 0 {
				continue
			}
			x += rect.Min.X
			bounds.Min.X = min(bounds.Min.X, x)
			bounds.Min.Y = min(bounds.Min.Y, y)
			bounds.Max.X = max(bounds.Max.X, x+1)
			bounds.Max.Y = y + 1
		}
	}
	return bounds
}

// fallbackFor is the fallback face that has r, at a size where it fits in w
// pixels, or nil if no installed font has it. It is also nil while the font
// is looked up in the background; the glyph is drawn once it is found.
func (t *termFont) fallbackFor(r rune, w int, style uint8) glyphFace {
	f := t.fallback.file(r)
	if f == nil {
		return nil
	}
	face := t.fallbackFace(f, t.px, style)
	if face == nil {
		return nil
	}
	// A glyph wider than its cells is drawn from a smaller size.
	if adv, ok := face.advance(r); ok && adv > float64(w)+0.5 {
		if small := t.fallbackFace(f, t.px*float64(w)/adv, style); small != nil {
			return small
		}
	}
	return face
}

// slant shears a mask to fake an italic, pivoting on the baseline.
func slant(src *image.Alpha, baseline int) *image.Alpha {
	dst := image.NewAlpha(src.Rect)
	w := src.Rect.Dx()
	for y := 0; y < src.Rect.Dy(); y++ {
		shift := int(math.Round(float64(baseline-y) * 0.2))
		for x := range w {
			if sx := x - shift; sx >= 0 && sx < w {
				dst.Pix[y*dst.Stride+x] = src.Pix[y*src.Stride+sx]
			}
		}
	}
	return dst
}

// fallbackFonts finds a font for characters the terminal font lacks (CJK,
// symbols). Looking one up runs fontconfig, so it happens in the background;
// gen counts finished lookups so the view knows to draw those cells again.
//
// A few workers do the lookups, newest request first: what is on screen now
// comes before what scrolled away. Past fontLookupsWaiting the oldest waiting
// request is dropped; a character still shown is asked for again.
type fallbackFonts struct {
	mu      sync.Mutex
	byRune  map[rune]*fontFile // nil: none found
	pending map[rune]bool      // waiting or being looked up
	waiting []rune             // oldest first; taken from the end
	workers int
	gen     atomic.Uint64
	notify  func()
	lookup  func(rune) *fontFile

	emojiOnce sync.Once
	emoji     *emojiFont // nil until it is read, or when there is none
}

// emojiFont is the system's emoji font, read in the background when it is
// first needed: until then, and without one, it is nil.
func (fb *fallbackFonts) emojiFont() *emojiFont {
	fb.emojiOnce.Do(func() {
		go func() {
			f := loadEmojiFont()
			if f == nil {
				return
			}
			fb.mu.Lock()
			fb.emoji = f
			fb.mu.Unlock()
			fb.gen.Add(1)
			if fb.notify != nil {
				fb.notify()
			}
		}()
	})
	fb.mu.Lock()
	defer fb.mu.Unlock()
	return fb.emoji
}

func newFallbackFonts(notify func()) *fallbackFonts {
	return &fallbackFonts{byRune: map[rune]*fontFile{}, pending: map[rune]bool{}, notify: notify, lookup: lookupFallbackFont}
}

// file is the font file that has r, or nil while it is looked up or when no
// installed font has it.
func (fb *fallbackFonts) file(r rune) *fontFile {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	f, known := fb.byRune[r]
	if !known && !fb.pending[r] {
		fb.pending[r] = true
		if len(fb.waiting) >= fontLookupsWaiting {
			delete(fb.pending, fb.waiting[0])
			fb.waiting = fb.waiting[1:]
		}
		fb.waiting = append(fb.waiting, r)
		if fb.workers < fontLookupWorkers {
			fb.workers++
			go fb.work()
		}
	}
	return f
}

// work looks up waiting characters until none is left.
func (fb *fallbackFonts) work() {
	for {
		fb.mu.Lock()
		if len(fb.waiting) == 0 {
			fb.workers--
			fb.mu.Unlock()
			return
		}
		r := fb.waiting[len(fb.waiting)-1]
		fb.waiting = fb.waiting[:len(fb.waiting)-1]
		fb.mu.Unlock()
		fb.found(r, fb.lookup(r))
	}
}

// found records the font for r, and has the cells drawn again if there is one.
func (fb *fallbackFonts) found(r rune, found *fontFile) {
	fb.mu.Lock()
	if len(fb.byRune) >= 4096 {
		clear(fb.byRune)
	}
	fb.byRune[r] = found
	delete(fb.pending, r)
	fb.mu.Unlock()
	if found != nil {
		fb.gen.Add(1)
		if fb.notify != nil {
			fb.notify()
		}
	}
}

// lookupFallbackFont is an installed font that has r, or nil.
func lookupFallbackFont(r rune) *fontFile {
	var found *fontFile
	candidates := []string{}
	if path, index, _ := fcMatch("monospace:charset=" + strconv.FormatInt(int64(r), 16)); path != "" {
		candidates = append(candidates, path+"#"+strconv.Itoa(index))
	}
	if path, index, _ := fcMatch(":charset=" + strconv.FormatInt(int64(r), 16)); path != "" {
		candidates = append(candidates, path+"#"+strconv.Itoa(index))
	}
	if runtime.GOOS == "darwin" {
		for _, p := range macFallbackFonts {
			candidates = append(candidates, p+"#0")
		}
	}
	if runtime.GOOS == "android" {
		candidates = append(candidates, "/system/fonts/NotoSansCJK-Regular.ttc#0", "/system/fonts/NotoSansSymbols-Regular-Subsetted.ttf#0", "/system/fonts/DroidSansFallback.ttf#0")
	}
	for _, c := range candidates {
		i := strings.LastIndexByte(c, '#')
		index, _ := strconv.Atoi(c[i+1:])
		f := loadFontFile(c[:i], index)
		if f == nil {
			continue
		}
		if f.covers(r) {
			found = f
			break
		}
	}
	return found
}

// boxGlyph draws box drawing, block, braille and powerline characters from
// geometry, so lines meet exactly across cells whatever the font. It returns
// nil for any other character.
func boxGlyph(r rune, w, h, thin int) *image.Alpha {
	switch {
	case r >= 0x2500 && r <= 0x257f:
		return boxLines(r, w, h, thin)
	case r >= 0x2580 && r <= 0x259f:
		return blockElement(r, w, h)
	case r >= 0x2800 && r <= 0x28ff:
		return braille(r, w, h)
	case r >= 0xe0b0 && r <= 0xe0b3:
		return powerline(r, w, h, thin)
	}
	return nil
}

// fillRect covers a rectangle of the mask fully.
func fillRect(m *image.Alpha, x0, y0, x1, y1 int) {
	b := m.Rect
	x0, y0, x1, y1 = max(x0, b.Min.X), max(y0, b.Min.Y), min(x1, b.Max.X), min(y1, b.Max.Y)
	for y := y0; y < y1; y++ {
		row := m.Pix[y*m.Stride:]
		for x := x0; x < x1; x++ {
			row[x] = 255
		}
	}
}

// plot raises a pixel's coverage to a, which is clamped to 1.
func plot(m *image.Alpha, x, y int, a float64) {
	if a > 0 {
		i := y*m.Stride + x
		m.Pix[i] = max(m.Pix[i], uint8(255*math.Min(1, a)))
	}
}

// boxArms lists, for U+2500–U+257F, the weight of the arm towards the top,
// right, bottom and left: 0 none, 1 light, 2 heavy, 3 double, four digits a
// character. Arcs and diagonals (0000) are drawn separately.
const boxArms = "" +
	"010102021010202001010202101020200101020210102020011002100120022000110012002100221100120021002200" +
	"100110022001200211101210211011202120221012202220101110122011102120212012102220220111011202110212" +
	"012101220221022211011102120112022101210222012202111111121211121221111121212121122211112212212212" +
	"122221222221222201010202101020200303303003100130033000130031003313003100330010033001300313103130" +
	"333010133031303303130131033313033101330313133131333300000000000000000000000000000001100001000010" +
	"00022000020000200201102001022010"

func boxArmsOf(r rune) (arms [4]int8) {
	for j := range arms {
		arms[j] = int8(boxArms[int(r-0x2500)*4+j] - '0')
	}
	return arms
}

func isDashed(r rune) int {
	switch r {
	case 0x2504, 0x2505, 0x2506, 0x2507:
		return 3
	case 0x2508, 0x2509, 0x250a, 0x250b:
		return 4
	case 0x254c, 0x254d, 0x254e, 0x254f:
		return 2
	}
	return 0
}

func boxLines(r rune, w, h, thin int) *image.Alpha {
	m := image.NewAlpha(image.Rect(0, 0, w, h))
	if r >= 0x256d && r <= 0x2570 {
		arc(m, r, w, h, thin)
		return m
	}
	if r >= 0x2571 && r <= 0x2573 {
		if r != 0x2572 {
			diagonal(m, w, h, thin, false)
		}
		if r != 0x2571 {
			diagonal(m, w, h, thin, true)
		}
		return m
	}
	arms := boxArmsOf(r)
	drawArms(m, arms, thin)
	if n := isDashed(r); n > 0 {
		cutDashes(m, n, arms[0] > 0)
	}
	return m
}

// heavyLine is the width of a heavy line.
func heavyLine(thin int) int { return max(thin*2, thin+1) }

// armWidth is how wide an arm is across its direction; a double line is
// two thin strokes with a thin gap.
func armWidth(a int8, thin int) int {
	switch a {
	case 0:
		return 0
	case 2:
		return heavyLine(thin)
	case 3:
		return 3 * thin
	}
	return thin
}

// armStrokes is where an arm's strokes start across it, centred on c, and
// how wide they are.
func armStrokes(a int8, c, thin int) (starts []int, lw int) {
	switch a {
	case 3:
		return []int{c - 3*thin/2, c - 3*thin/2 + 2*thin}, thin
	case 2:
		heavy := heavyLine(thin)
		return []int{c - heavy/2}, heavy
	}
	return []int{c - thin/2}, thin
}

// drawArms strokes the arms towards the top, right, bottom and left from the
// cell's centre. Each reaches the far side of the arms across it (or the
// centre).
func drawArms(m *image.Alpha, arms [4]int8, thin int) {
	w, h := m.Rect.Dx(), m.Rect.Dy()
	mx, my := w/2, h/2
	vw := max(armWidth(arms[0], thin), armWidth(arms[2], thin)) // widest vertical arm
	hw := max(armWidth(arms[1], thin), armWidth(arms[3], thin)) // widest horizontal arm
	for i, a := range arms {
		if a == 0 {
			continue
		}
		if i%2 == 0 { // up, down
			starts, lw := armStrokes(a, mx, thin)
			reach := max(hw, armWidth(a, thin))
			y0, y1 := 0, my-reach/2+reach
			if i == 2 {
				y0, y1 = my-reach/2, h
			}
			for _, x0 := range starts {
				fillRect(m, x0, y0, x0+lw, y1)
			}
			continue
		}
		starts, lw := armStrokes(a, my, thin) // right, left
		reach := max(vw, armWidth(a, thin))
		x0, x1 := 0, mx-reach/2+reach
		if i == 1 {
			x0, x1 = mx-reach/2, w
		}
		for _, y0 := range starts {
			fillRect(m, x0, y0, x1, y0+lw)
		}
	}
}

// cutDashes cuts gaps into a line: n dashes per cell.
func cutDashes(m *image.Alpha, n int, vertical bool) {
	w, h := m.Rect.Dx(), m.Rect.Dy()
	size := w
	if vertical {
		size = h
	}
	for k := range n {
		g0 := (k*size)/n + (size/n)*2/3
		g1 := min(((k+1)*size)/n, size)
		if vertical {
			for y := g0; y < g1; y++ {
				clear(m.Pix[y*m.Stride : y*m.Stride+w])
			}
			continue
		}
		for y := range h {
			clear(m.Pix[y*m.Stride+g0 : y*m.Stride+g1])
		}
	}
}

// arc draws the rounded corners ╭ ╮ ╯ ╰ with antialiasing.
func arc(m *image.Alpha, r rune, w, h, thin int) {
	cx := float64(w)/2 - 0.5
	cy := float64(h)/2 - 0.5
	rad := math.Min(float64(w), float64(h)) / 2
	// Direction of the arc's centre from the cell centre.
	dx, dy := 1.0, 1.0
	switch r {
	case 0x256e: // ╮ down and left
		dx = -1
	case 0x256f: // ╯ up and left
		dx, dy = -1, -1
	case 0x2570: // ╰ up and right
		dy = -1
	}
	ox, oy := cx+dx*rad, cy+dy*rad
	half := float64(thin) / 2
	for y := range h {
		for x := range w {
			px, py := float64(x), float64(y)
			inX := (px-ox)*dx <= 0
			inY := (py-oy)*dy <= 0
			d := math.Inf(1)
			switch {
			case inX && inY:
				d = math.Abs(math.Hypot(px-ox, py-oy) - rad)
			case inX && (py-cy)*dy >= 0: // straight part towards the vertical edge
				d = math.Abs(px - cx)
			case inY && (px-cx)*dx >= 0:
				d = math.Abs(py - cy)
			}
			plot(m, x, y, half+0.5-d)
		}
	}
}

func diagonal(m *image.Alpha, w, h, thin int, down bool) {
	half := float64(thin) / 2
	length := math.Hypot(float64(w), float64(h))
	for y := range h {
		for x := range w {
			px, py := float64(x)+0.5, float64(y)+0.5
			var d float64
			if down { // ╲ from top left to bottom right
				d = math.Abs(float64(h)*px-float64(w)*py) / length
			} else { // ╱ from bottom left to top right
				d = math.Abs(float64(h)*px+float64(w)*py-float64(w*h)) / length
			}
			plot(m, x, y, half+0.5-d)
		}
	}
}

func blockElement(r rune, w, h int) *image.Alpha {
	m := image.NewAlpha(image.Rect(0, 0, w, h))
	eighthH := func(n int) int { return int(math.Round(float64(h*n) / 8)) }
	eighthW := func(n int) int { return int(math.Round(float64(w*n) / 8)) }
	hw, hh := w/2, h/2
	switch {
	case r == 0x2580:
		fillRect(m, 0, 0, w, hh)
	case r >= 0x2581 && r <= 0x2588:
		fillRect(m, 0, h-eighthH(int(r-0x2580)), w, h)
	case r >= 0x2589 && r <= 0x258f:
		fillRect(m, 0, 0, eighthW(int(0x2590-r)), h)
	case r == 0x2590:
		fillRect(m, hw, 0, w, h)
	case r >= 0x2591 && r <= 0x2593:
		for i := range m.Pix { // shades ░ ▒ ▓
			m.Pix[i] = uint8(64 * (r - 0x2590))
		}
	case r == 0x2594:
		fillRect(m, 0, 0, w, eighthH(1))
	case r == 0x2595:
		fillRect(m, w-eighthW(1), 0, w, h)
	default: // quadrants ▖ to ▟: top left, top right, bottom left, bottom right
		q := "0010000110001011100111101101010001100111"[(r-0x2596)*4:]
		for i, b := range [4][4]int{{0, 0, hw, hh}, {hw, 0, w, hh}, {0, hh, hw, h}, {hw, hh, w, h}} {
			if q[i] == '1' {
				fillRect(m, b[0], b[1], b[2], b[3])
			}
		}
	}
	return m
}

func braille(r rune, w, h int) *image.Alpha {
	m := image.NewAlpha(image.Rect(0, 0, w, h))
	bits := int(r - 0x2800)
	// Dot positions: bit → (column, row).
	pos := [8][2]int{{0, 0}, {0, 1}, {0, 2}, {1, 0}, {1, 1}, {1, 2}, {0, 3}, {1, 3}}
	dot := max(1, int(math.Round(float64(w)/5)))
	for i, p := range pos {
		if bits&(1<<i) == 0 {
			continue
		}
		x := int(math.Round(float64(w)*(0.3+0.4*float64(p[0])))) - dot/2
		y := int(math.Round(float64(h)*(0.14+0.24*float64(p[1])))) - dot/2
		fillRect(m, x, y, x+dot, y+dot)
	}
	return m
}

// powerline draws the separators  and their thin variants.
func powerline(r rune, w, h, thin int) *image.Alpha {
	m := image.NewAlpha(image.Rect(0, 0, w, h))
	for y := range h {
		// Distance from the vertical centre, 0 in the middle, 1 at an edge.
		t := math.Abs(float64(y)+0.5-float64(h)/2) / (float64(h) / 2)
		reach := (1 - t) * float64(w)
		for x := range w {
			px := float64(x) + 0.5
			if r == 0xe0b2 || r == 0xe0b3 {
				px = float64(w) - px
			}
			var a float64
			if r == 0xe0b0 || r == 0xe0b2 {
				a = reach - px + 0.5
			} else {
				a = float64(thin)/2 + 0.5 - math.Abs(px-reach)*float64(h)/math.Hypot(float64(h), float64(2*w))
			}
			if a > 0 {
				m.Pix[y*m.Stride+x] = uint8(255 * math.Min(1, a))
			}
		}
	}
	return m
}
