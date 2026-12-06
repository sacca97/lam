//go:build gui

package app

/*
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

// Matches GhosttyStyle / GhosttyStyleColor in <ghostty/vt/style.h>.
typedef struct {
	uint8_t r;
	uint8_t g;
	uint8_t b;
} lamGhosttyColorRgb;

typedef union {
	uint8_t palette;
	lamGhosttyColorRgb rgb;
	uint64_t _padding;
} lamGhosttyStyleColorValue;

typedef struct {
	int tag; // 0=none, 1=palette, 2=rgb
	lamGhosttyStyleColorValue value;
} lamGhosttyStyleColor;

typedef struct {
	size_t size;
	lamGhosttyStyleColor fg_color;
	lamGhosttyStyleColor bg_color;
	lamGhosttyStyleColor underline_color;
	bool bold;
	bool italic;
	bool faint;
	bool blink;
	bool inverse;
	bool invisible;
	bool strikethrough;
	bool overline;
	int underline;
} lamGhosttyStyle;

static void initLamGhosttyStyle(lamGhosttyStyle *s) {
	s->size = sizeof(lamGhosttyStyle);
}

static int lamGhosttyStyleUnderline(const lamGhosttyStyle *s) {
	return s->underline;
}

static int lamGhosttyStyleUnderlineColorTag(const lamGhosttyStyle *s) {
	return s->underline_color.tag;
}

static uint8_t lamGhosttyStyleUnderlinePalette(const lamGhosttyStyle *s) {
	return s->underline_color.value.palette;
}

static void lamGhosttyStyleUnderlineRGB(const lamGhosttyStyle *s, uint8_t *r, uint8_t *g, uint8_t *b) {
	*r = s->underline_color.value.rgb.r;
	*g = s->underline_color.value.rgb.g;
	*b = s->underline_color.value.rgb.b;
}
*/
import "C"

import (
	"image/color"
	"unsafe"

	gh "go.mitchellh.com/libghostty"
)

type termStyleReader struct {
	style C.lamGhosttyStyle
	keys  [1]gh.RenderStateRowCellsData
	vals  [1]unsafe.Pointer
}

func (r *termStyleReader) readUnderline(rc *gh.RenderStateRowCells, def color.NRGBA, pal *gh.Palette) (gh.SGRUnderline, color.NRGBA) {
	C.initLamGhosttyStyle(&r.style)
	r.keys[0] = gh.RenderStateRowCellsDataStyle
	r.vals[0] = unsafe.Pointer(&r.style)
	if rc.GetMulti(r.keys[:], r.vals[:]) != nil {
		return gh.UnderlineNone, def
	}
	ul := gh.SGRUnderline(C.lamGhosttyStyleUnderline(&r.style))
	switch C.lamGhosttyStyleUnderlineColorTag(&r.style) {
	case 2: // GHOSTTY_STYLE_COLOR_RGB
		var cr, cg, cb C.uint8_t
		C.lamGhosttyStyleUnderlineRGB(&r.style, &cr, &cg, &cb)
		return ul, color.NRGBA{R: uint8(cr), G: uint8(cg), B: uint8(cb), A: 255}
	case 1: // GHOSTTY_STYLE_COLOR_PALETTE
		idx := uint8(C.lamGhosttyStyleUnderlinePalette(&r.style))
		return ul, rgbOf(pal[idx])
	default:
		return ul, def
	}
}
