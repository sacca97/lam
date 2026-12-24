//go:build gui

package app

/*
#cgo pkg-config: libghostty-vt-static
#cgo CFLAGS: -DGHOSTTY_STATIC
#include <string.h>
#include <ghostty/vt.h>

// lamCell is what a cell of a row looks like, with its text at text in the
// row's buffer.
typedef struct {
	uint32_t text, len;
	uint8_t fg[3], bg[3], ul[3]; // ul[0] is the index of a palette colour
	uint8_t has_fg, has_bg, styled, wide;
	uint8_t bold, italic, faint, inverse, strike;
	uint8_t underline, ul_tag;
} lamCell;

enum { lamRowFailed = -1, lamRowNoRoom = -2 };

// lamReadRow reads every cell of a row, and returns how many there are. One
// call from Go for the row, not a few for each cell: those took most of the
// time of drawing a screen.
static int lamReadRow(GhosttyRenderStateRowCells cells, lamCell *out, int room, uint8_t *text, size_t cap) {
	int n = 0;
	size_t used = 0;
	while (ghostty_render_state_row_cells_next(cells)) {
		if (n == room) return lamRowNoRoom;
		lamCell *c = &out[n++];
		memset(c, 0, sizeof *c);
		c->text = (uint32_t)used;
		GhosttyBuffer buf = {text + used, cap - used, 0};
		GhosttyResult r = ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_GRAPHEMES_UTF8, &buf);
		if (r == GHOSTTY_OUT_OF_SPACE) return lamRowNoRoom;
		if (r != GHOSTTY_SUCCESS) return lamRowFailed;
		c->len = (uint32_t)buf.len;
		used += buf.len;
		if (c->len > 1) {
			GhosttyCell raw;
			GhosttyCellWide wide = GHOSTTY_CELL_WIDE_NARROW;
			if (ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_RAW, &raw) == GHOSTTY_SUCCESS)
				ghostty_cell_get(raw, GHOSTTY_CELL_DATA_WIDE, &wide);
			c->wide = wide == GHOSTTY_CELL_WIDE_WIDE;
		}
		// An erased cell can have a background without being styled.
		GhosttyColorRgb rgb;
		if (ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_BG_COLOR, &rgb) == GHOSTTY_SUCCESS) {
			c->has_bg = 1;
			c->bg[0] = rgb.r; c->bg[1] = rgb.g; c->bg[2] = rgb.b;
		}
		bool styled = false;
		if (ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_HAS_STYLING, &styled) != GHOSTTY_SUCCESS || !styled) continue;
		if (ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_FG_COLOR, &rgb) == GHOSTTY_SUCCESS) {
			c->has_fg = 1;
			c->fg[0] = rgb.r; c->fg[1] = rgb.g; c->fg[2] = rgb.b;
		}
		GhosttyStyle st = GHOSTTY_INIT_SIZED(GhosttyStyle);
		if (ghostty_render_state_row_cells_get(cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_STYLE, &st) != GHOSTTY_SUCCESS) continue;
		c->styled = 1;
		c->bold = st.bold; c->italic = st.italic; c->faint = st.faint;
		c->inverse = st.inverse; c->strike = st.strikethrough;
		c->underline = (uint8_t)st.underline;
		if (st.underline == 0) continue;
		c->ul_tag = (uint8_t)st.underline_color.tag;
		if (st.underline_color.tag == GHOSTTY_STYLE_COLOR_RGB) {
			rgb = st.underline_color.value.rgb;
			c->ul[0] = rgb.r; c->ul[1] = rgb.g; c->ul[2] = rgb.b;
		} else if (st.underline_color.tag == GHOSTTY_STYLE_COLOR_PALETTE) {
			c->ul[0] = st.underline_color.value.palette;
		}
	}
	return n;
}
*/
import "C" //nolint:gocritic // dupImport: cgo's generated code imports unsafe a second time, as _cgo_unsafe

import (
	"image/color"
	"slices"
	"strings"
	"unsafe" //nolint:gocritic // dupImport: cgo's generated code imports unsafe a second time, as _cgo_unsafe

	gh "go.mitchellh.com/libghostty"
)

// rowReader holds what a row is read into, kept from one row to the next.
type rowReader struct {
	cells []C.lamCell
	text  []byte
}

// cellsHandle is the C iterator in rc, the only thing a RenderStateRowCells
// holds: this does not compile once that is no longer so.
func cellsHandle(rc *gh.RenderStateRowCells) C.GhosttyRenderStateRowCells {
	const _ = -(unsafe.Sizeof(*rc) ^ unsafe.Sizeof(uintptr(0)))
	return *(*C.GhosttyRenderStateRowCells)(unsafe.Pointer(rc))
}

// read reads the row v.ri is at; ok is false when it cannot be read.
func (r *rowReader) read(v *termView) (cells []C.lamCell, ok bool) {
	if len(r.cells) < v.cols+1 {
		r.cells = make([]C.lamCell, v.cols+1)
	}
	if len(r.text) == 0 {
		r.text = make([]byte, 4096)
	}
	for {
		if v.ri.Cells(v.rc) != nil {
			return nil, false
		}
		n := C.lamReadRow(cellsHandle(v.rc), &r.cells[0], C.int(len(r.cells)), (*C.uint8_t)(&r.text[0]), C.size_t(len(r.text)))
		switch {
		case n >= 0:
			return r.cells[:n], true
		case n == C.lamRowFailed || len(r.text) > 1<<24:
			return nil, false
		}
		r.text = make([]byte, 2*len(r.text))
		r.cells = make([]C.lamCell, 2*len(r.cells))
	}
}

func (v *termView) readRow(line *termLine) bool {
	line.cells = line.cells[:0]
	cells, ok := v.reader.read(v)
	if !ok {
		return false
	}
	line.cells = slices.Grow(line.cells, len(cells))
	defFg, defBg := rgbOf(v.colors.Foreground), rgbOf(v.colors.Background)
	var selected *gh.RenderStateRowSelection
	if v.sel.active {
		selected, _ = v.ri.Selection()
	}
	wideTail := false
	for x := range cells {
		from := &cells[x]
		c := termCell{span: 1, fg: defFg, bg: defBg, text: v.cellText(v.reader.text[from.text : from.text+from.len])}
		if from.wide != 0 && c.text != "" {
			c.span = 2
		}
		c.skip = wideTail && c.text == ""
		wideTail = c.span == 2
		v.styleCell(&c, from)
		if selected != nil && x >= int(selected.StartX) && x <= int(selected.EndX) {
			c.bg = v.th.Selection
			if c.fg == c.bg {
				c.fg = defFg
			}
		}
		line.cells = append(line.cells, c)
	}
	return true
}

// cellText is a cell's text as a string, made once per distinct text: a
// screen of CJK or box drawing would otherwise make one per cell on every
// redraw. It is "" where a picture is drawn.
func (v *termView) cellText(b []byte) string {
	switch {
	case len(b) == 0:
		return ""
	case len(b) == 1 && b[0] < 0x80:
		return asciiText[b[0]]
	}
	t, ok := v.graphemes[string(b)] // looking up does not allocate
	if !ok {
		if strings.HasPrefix(string(b), imagePlaceholder) {
			return ""
		}
		if v.graphemes == nil || len(v.graphemes) >= 4096 {
			v.graphemes = make(map[string]string)
		}
		t = string(b)
		v.graphemes[t] = t
	}
	return t
}

func cellRGB(c [3]C.uint8_t) color.NRGBA {
	return color.NRGBA{R: uint8(c[0]), G: uint8(c[1]), B: uint8(c[2]), A: 255}
}

// styleCell gives a cell its colours and style, and makes its text legible
// on its background.
func (v *termView) styleCell(c *termCell, from *C.lamCell) {
	if from.has_fg != 0 {
		c.fg = cellRGB(from.fg)
	}
	if from.has_bg != 0 {
		c.bg = cellRGB(from.bg)
	}
	want := 3.0
	if from.styled != 0 {
		if from.bold != 0 {
			c.style |= styleBold
		}
		if from.italic != 0 {
			c.style |= styleItalic
		}
		if from.inverse != 0 {
			c.fg, c.bg = c.bg, c.fg
		}
		if from.faint != 0 {
			c.fg = mix(c.fg, c.bg, 0.45)
			want = 2
		}
		c.strike = from.strike != 0
		if from.underline != 0 {
			c.ul, c.ulColor = gh.SGRUnderline(from.underline), c.fg
			switch from.ul_tag {
			case C.GHOSTTY_STYLE_COLOR_RGB:
				c.ulColor = cellRGB(from.ul)
			case C.GHOSTTY_STYLE_COLOR_PALETTE:
				c.ulColor = rgbOf(v.colors.Palette[from.ul[0]])
			}
		}
	}
	if c.text != "" && c.fg != c.bg { // the same colour is hidden on purpose
		c.fg = v.contrast.legible(c.fg, c.bg, want)
	}
}
