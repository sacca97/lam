//go:build gui

package app

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	_ "image/gif" // the formats a picture is shown from
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"gioui.org/op/paint"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	previewTextMax  = 5 << 20 // bytes of a text shown; the rest is left out
	previewMDMax    = 1 << 20 // a longer markdown file is shown as text
	previewImageMax = 32 << 20
	previewPixels   = 50 << 20 // a small file can unpack into a huge picture
	previewSide     = 4096     // pictures are scaled down to this for the GPU
	tabStop         = 4
)

type previewKind int

const (
	previewText previewKind = iota
	previewMarkdown
	previewLatex
	previewImage
	previewBinary
)

// previewDoc is a file read and made ready to show.
type previewDoc struct {
	info  fileInfo
	kind  previewKind
	data  string      // of a text or markdown
	lines []string    // of data
	spans [][]synSpan // the colours of each line, nil for a plain text
	cut   bool        // only the start of the file is here
	op    paint.ImageOp
	size  image.Point // of the picture in the file
	tex   *texDoc     // of a LaTeX document
	files *texFiles   // that it takes in

	// For the editor, see gui_editor.go.
	hash     string // of the file as it is
	editable bool
	why      string // it cannot be edited
	bom      bool   // the file starts with a byte order mark
	crlf     bool   // its lines end as on Windows
	lang     *language
	syn      []synState // what each line leaves open; nil when it has no colours
}

// page is whether the file is shown as the page it describes.
func (d *previewDoc) page() bool { return d.kind == previewMarkdown || d.kind == previewLatex }

// docPos is a place in the text shown: an item (a row, or an item of the
// markdown's layout) and a byte in it.
type docPos struct{ item, off int }

func (a docPos) less(b docPos) bool { return a.item < b.item || a.item == b.item && a.off < b.off }

// sameAs is whether saving the document as it is would write data.
func (d *previewDoc) sameAs(data []byte) bool {
	if d.bom || d.crlf {
		return bytes.Equal(d.bytes(), data)
	}
	return d.data == string(data) // compared without a copy
}

// textRow is a piece of a line as wide as the preview.
type textRow struct{ line, from, to int }

func isMarkdownName(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".markdown", ".mdown", ".mkd":
		return true
	}
	return false
}

func isLatexName(name string) bool { return strings.EqualFold(path.Ext(name), ".tex") }

func isImageName(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

// readPreview reads a file for the preview.
func readPreview(c *lamClient, p string) (*previewDoc, error) {
	limit := int64(previewTextMax)
	if isImageName(p) {
		limit = previewImageMax
	}
	var b bytes.Buffer
	info, err := c.CopyFile(&b, p, limit)
	if err != nil {
		return nil, err
	}
	d, err := newPreviewDoc(info, b.Bytes())
	if err == nil && d.kind == previewLatex {
		newTexSetter() // reads its font here, not while drawing
		d.files = newTexFiles(p, func(name string, limit int64) ([]byte, error) {
			var b bytes.Buffer
			info, err := c.CopyFile(&b, name, limit)
			if err == nil && info.Size > limit {
				err = fmt.Errorf("%s is too big", name)
			}
			return b.Bytes(), err
		})
		d.tex = parseLatex(d.data, d.files)
	}
	return d, err
}

func newPreviewDoc(info fileInfo, data []byte) (*previewDoc, error) {
	d := &previewDoc{info: info, cut: info.Size > int64(len(data)), hash: textHash(data)}
	whole := data
	switch http.DetectContentType(data) {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return d, d.readImage(data)
	}
	if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
		d.kind = previewBinary
		return d, nil
	}
	if d.cut { // not in the middle of a character
		for i := 0; i < utf8.UTFMax && len(data) > 0; i++ {
			if r, n := utf8.DecodeLastRune(data); r != utf8.RuneError || n != 1 {
				break
			}
			data = data[:len(data)-1]
		}
	}
	text := strings.TrimPrefix(strings.ToValidUTF8(string(data), "\uFFFD"), "\uFEFF")
	d.bom = bytes.HasPrefix(data, []byte("\uFEFF"))
	// Only when all lines end so: a mixed file keeps what it has.
	n := strings.Count(text, "\r\n")
	if d.crlf = n > 0 && n == strings.Count(text, "\n"); d.crlf {
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	d.data = text
	d.lines = strings.Split(d.data, "\n")
	d.lang = languageOf(info.Path)
	if d.lang != nil && len(d.data) <= highlightMax {
		d.spans, d.syn = make([][]synSpan, len(d.lines)), make([]synState, len(d.lines))
		d.colour(0, len(d.lines))
	}
	switch {
	case d.cut || len(whole) > maxEditSize:
		d.why = "too long to edit here"
	case !d.sameAs(whole):
		d.why = "not UTF-8 text" // saving it would change more than was edited
	default:
		d.editable = true
	}
	if isMarkdownName(info.Path) && !d.cut && len(d.data) <= previewMDMax {
		d.kind = previewMarkdown
	}
	if isLatexName(info.Path) && !d.cut && len(d.data) <= previewMDMax {
		d.kind = previewLatex
	}
	return d, nil
}

func (d *previewDoc) readImage(data []byte) error {
	d.kind = previewImage
	if d.cut {
		return fmt.Errorf("the picture is too big to show: %s", byteSize(d.info.Size))
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("cannot read the picture: %w", err)
	}
	d.size = image.Pt(cfg.Width, cfg.Height)
	if int64(cfg.Width)*int64(cfg.Height) > previewPixels {
		return fmt.Errorf("the picture is too big to show: %d × %d", cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("cannot read the picture: %w", err)
	}
	d.op = paint.NewImageOp(onChecks(scaledToFit(img, previewSide)))
	return nil
}

func scaledToFit(img image.Image, side int) image.Image {
	b := img.Bounds()
	long := max(b.Dx(), b.Dy())
	if long <= side {
		return img
	}
	out := image.NewRGBA(image.Rect(0, 0, max(1, b.Dx()*side/long), max(1, b.Dy()*side/long)))
	xdraw.ApproxBiLinear.Scale(out, out.Bounds(), img, b, xdraw.Src, nil)
	return out
}

// onChecks puts a picture that is transparent in places on light and grey
// squares, so it can be seen on any theme.
func onChecks(img image.Image) image.Image {
	if o, ok := img.(interface{ Opaque() bool }); ok && o.Opaque() {
		return img
	}
	b := img.Bounds()
	out := image.NewRGBA(image.Rectangle{Max: b.Size()})
	const side = 8
	for y := range b.Dy() {
		for x := range b.Dx() {
			c := color.RGBA{R: 255, G: 255, B: 255, A: 255}
			if (x/side+y/side)%2 == 1 {
				c = color.RGBA{R: 226, G: 228, B: 232, A: 255}
			}
			out.SetRGBA(x, y, c)
		}
	}
	xdraw.Draw(out, out.Bounds(), img, b.Min, xdraw.Over)
	return out
}

func byteSize(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d bytes", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}

// shownText is a piece of a line with its tabs as spaces.
func shownText(s string) string {
	if !strings.ContainsAny(s, "\t\r") {
		return s
	}
	var b strings.Builder
	col := 0
	for _, r := range s {
		if r == '\t' {
			n := tabStop - col%tabStop
			b.WriteString(strings.Repeat(" ", n))
			col += n
			continue
		}
		if r == '\r' {
			continue
		}
		b.WriteRune(r)
		col++
	}
	return b.String()
}

// wrapRows cuts the lines into rows of at most cols columns.
func wrapRows(lines []string, cols int) []textRow {
	rows := make([]textRow, 0, len(lines))
	for i, l := range lines {
		if len(l) <= cols && !strings.ContainsRune(l, '\t') {
			rows = append(rows, textRow{i, 0, len(l)})
			continue
		}
		from, col := 0, 0
		word, wordCol := 0, 0 // where the last word starts
		for at, r := range l {
			w := 1
			switch {
			case r == '\t':
				w = tabStop - col%tabStop
			case r >= 0x1100 && (r < 0x2000 || r >= 0x2e80): // about where the double width letters are
				w = 2
			}
			if col+w > cols && at > from {
				// Before the word, unless it takes most of the row.
				if word > from && wordCol*3 > cols {
					rows = append(rows, textRow{i, from, word})
					from, col = word, col-wordCol
				} else {
					rows = append(rows, textRow{i, from, at})
					from, col = at, 0
				}
				if r == '\t' {
					w = tabStop - col%tabStop
				}
			}
			col += w
			if r == ' ' || r == '\t' {
				word, wordCol = at+1, col
			}
		}
		rows = append(rows, textRow{i, from, len(l)})
	}
	return rows
}

// nearestOffset is the character boundary of s nearest to x; width is how
// far its first n bytes reach.
func nearestOffset(s string, x float32, width func(n int) float32) int {
	offs := make([]int, 0, len(s)+1)
	for i := range s {
		offs = append(offs, i)
	}
	offs = append(offs, len(s))
	k := sort.Search(len(offs), func(i int) bool { return width(offs[i]) >= x })
	switch {
	case k == len(offs):
		k--
	case k > 0 && x-width(offs[k-1]) < width(offs[k])-x:
		k--
	}
	return offs[k]
}
