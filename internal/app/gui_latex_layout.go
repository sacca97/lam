//go:build gui

package app

import (
	"slices"
	"strings"
)

// A LaTeX document's blocks become the same positioned items a markdown page
// is made of, so it is selected, searched and drawn like one.

func layoutLatex(doc *texDoc, width, size float32, ruler mdRuler, math *texSetter) *mdLayout {
	b := &mdBuilder{ruler: ruler, size: size, math: math, out: &mdLayout{Anchors: map[string]float32{}}}
	b.texBlocks(doc.blocks, 0, width, size)
	b.out.Height = b.y + size
	return b.out
}

func (b *mdBuilder) texBlocks(blocks []*texBlock, x, width, gap float32) {
	first := true
	for _, t := range blocks {
		if t.kind == texParagraph && len(t.words) == 0 { // only the place of a label
			b.texAnchors(t.anchors)
			continue
		}
		if !first {
			b.gap(gap)
			if t.kind == texHeading {
				b.gap(b.size * 0.6)
			}
		}
		first = false
		b.texBlock(t, x, width)
	}
}

func (b *mdBuilder) texAnchors(names []string) {
	for _, n := range names {
		b.out.Anchors[n] = max(0, b.y-b.size)
	}
}

// texWords are a block's words at the page's size, their formulas set.
func (b *mdBuilder) texWords(in []mdWord, scale, width float32) []mdWord {
	out := slices.Clone(in)
	for i := range out {
		w := &out[i]
		if w.size == 0 {
			w.size = 1
		}
		w.size *= scale * b.size
		if !w.math {
			continue
		}
		if w.box = b.math.set(strings.TrimSuffix(strings.TrimPrefix(w.text, "$"), "$"), false, w.size, width); w.box == nil {
			w.math, w.mono = false, true // its source, then
		}
	}
	return out
}

func (b *mdBuilder) texFlow(words []mdWord, align texAlign, x, width, size float32) {
	from := len(b.out.Items)
	b.flow(words, x, width, size)
	b.out.Items = append(b.out.Items[:from], alignLines(b.out.Items[from:], align, x, width)...)
}

func (b *mdBuilder) texBlock(t *texBlock, x, width float32) {
	b.texAnchors(t.anchors)
	switch t.kind {
	case texParagraph:
		in := min(float32(t.indent)*b.size*1.5, width/2)
		size := b.size
		if len(t.words) > 0 && t.words[0].size > 1 {
			size *= t.words[0].size // the lines of a title are as far apart as it is big
			b.leading = 1.25
		}
		b.texFlow(b.texWords(t.words, 1, width-in), t.align, x+in, width-in, size)
		b.leading = 0
	case texHeading:
		scale := [...]float32{1.5, 1.25, 1.08, 1, 1, 1}[min(max(t.level, 1), 6)-1]
		b.leading = 1.25
		b.texFlow(b.texWords(t.words, scale, width), texLeft, x, width, b.size*scale)
		b.leading = 0
	case texFormula:
		m := b.math.set(t.math, true, b.size*1.05, width)
		if m == nil {
			b.plain(t.math, x, width, mdText, true)
			return
		}
		b.add(mdItem{Kind: mdText_, X: x, Y: b.y + m.Asc, W: m.W, Text: "$$" + t.math + "$$", Size: b.size, Color: mdText, Math: m})
		b.y += m.Asc + m.Desc
	case texListBlock:
		b.texList(t, x, width)
	case texQuote:
		in := b.size * 1.5
		b.texBlocks(t.blocks, x+in, max(width-2*in, width/2), b.size*0.7)
	case texGroup:
		gap := b.size * 0.6
		if t.level > 0 {
			gap = 0 // the lines of an algorithm
		}
		b.texBlocks(t.blocks, x, width, gap)
	case texCode:
		b.codeBlock(t.code, t.lang, x, width)
	case texTable:
		b.texTable(t, x, width)
	case texNote:
		pad := b.size * 0.8
		top, at := b.y, len(b.out.Items)
		b.gap(pad)
		words := b.texWords(t.words, 0.9, width)
		for i := range words {
			words[i].color = mdDim
		}
		b.texFlow(words, texCenter, x+pad, width-2*pad, b.size*0.9)
		b.gap(pad)
		b.out.Items = slices.Insert(b.out.Items, at, mdItem{Kind: mdBox, X: x, Y: top, W: width, H: b.y - top, Color: mdCodeBg, Radius: b.size * 0.375})
	case texRule:
		b.add(mdItem{Kind: mdBox, X: x, Y: b.y, W: width, H: 1, Color: mdRule})
		b.gap(1)
	case texPicture:
		w := width * t.width
		if t.width == 0 {
			w = min(float32(t.pic.w), width)
		}
		h := w * float32(t.pic.h) / float32(max(1, t.pic.w))
		if most := b.size * 40; h > most {
			w, h = w*most/h, most
		}
		b.add(mdItem{Kind: mdPicture, X: x + (width-w)/2, Y: b.y, W: w, H: h, Pic: t.pic})
		b.gap(h)
	}
}

func (b *mdBuilder) texList(t *texBlock, x, width float32) {
	indent := b.size * 2
	// References and the like: as wide as the widest mark, within reason.
	for _, it := range t.items {
		if !t.runIn && it.marker != nil {
			w := b.wordsWidth(b.texWords(it.marker, 1, width))
			indent = min(max(indent, w+b.size*0.6), b.size*4)
		}
	}
	b.depth++
	for i, it := range t.items {
		if i > 0 {
			b.gap(b.size * 0.35)
		}
		b.texAnchors(it.anchors)
		blocks := it.blocks
		mark := b.texWords(it.marker, 1, width)
		runIn := t.runIn || b.wordsWidth(mark) > indent-b.size*0.3
		switch {
		case it.marker == nil:
			b.bullet(x+indent-b.size*0.9, b.y+b.size*0.75)
		case len(mark) == 0:
		case !runIn:
			y := b.y
			b.texFlow(mark, texRight, x, indent-b.size*0.5, b.size)
			b.y = y
		default: // the mark starts the text
			lead := append(slices.Clone(it.marker), mdWord{space: true, size: 1}, mdWord{space: true, size: 1})
			if len(blocks) > 0 && blocks[0].kind == texParagraph {
				p := *blocks[0]
				p.words = append(lead, p.words...)
				blocks = append([]*texBlock{&p}, blocks[1:]...)
			} else {
				blocks = append([]*texBlock{{kind: texParagraph, words: lead}}, blocks...)
			}
		}
		top := b.y
		b.texBlocks(blocks, x+indent, width-indent, b.size*0.5)
		if b.y == top {
			b.gap(b.size * 1.5)
		}
	}
	b.depth--
}

// texTable lays a table out: lines only where the document has them.
func (b *mdBuilder) texTable(t *texBlock, x, width float32) {
	g := t.table
	cols := len(g.aligns)
	for _, r := range g.rows {
		n := 0
		for _, c := range r {
			n += c.span
		}
		cols = max(cols, n)
	}
	if cols == 0 {
		return
	}
	pad, vpad := b.size*0.6, b.size*0.2
	// Each column as wide as its widest cell, then what a wider cell over
	// several still lacks.
	colW := make([]float32, cols)
	for _, wide := range []bool{false, true} {
		for _, r := range g.rows {
			at := 0
			for _, c := range r {
				if c.span > 1 == wide {
					w := b.wordsWidth(b.texWords(c.words, 1, width)) + 2*pad
					if lack := w - sumF(colW[at:at+c.span]); lack > 0 {
						for i := at; i < at+c.span; i++ {
							colW[i] += lack / float32(c.span)
						}
					}
				}
				at += c.span
			}
		}
	}
	if total := sumF(colW); total > width {
		// Narrow columns keep their width, and the wide ones share the rest.
		fair, left := width/float32(cols), width
		var wide float32
		for _, w := range colW {
			if w <= fair {
				left -= w
			} else {
				wide += w
			}
		}
		for i, w := range colW {
			if w > fair {
				colW[i] = w * left / wide
			}
		}
	}
	total := sumF(colW)
	left := x + (width-total)/2
	top := b.y
	rule := func(n int) {
		seen := map[texSpan]bool{}
		for _, s := range g.rules[n] {
			if s.to == 0 {
				s.to = cols
			}
			s.from, s.to = min(s.from, cols), min(s.to, cols)
			if s.from >= s.to || seen[s] {
				continue
			}
			seen[s] = true
			b.add(mdItem{Kind: mdBox, X: left + sumF(colW[:s.from]), Y: b.y, W: sumF(colW[s.from:s.to]), H: 1, Color: mdDim})
		}
		if len(seen) > 0 {
			b.y++
		}
	}
	for n, r := range g.rows {
		rule(n)
		rowTop, h := b.y, float32(0)
		at := 0
		for _, c := range r {
			w := sumF(colW[at : at+c.span])
			align := texLeft
			if c.own {
				align = c.align
			} else if at < len(g.aligns) {
				align = g.aligns[at]
			}
			sub := &mdBuilder{ruler: b.ruler, size: b.size, math: b.math, y: rowTop + vpad, out: &mdLayout{}}
			inner := max(w-2*pad, b.size)
			sub.texFlow(sub.texWords(c.words, 1, inner), align, left+sumF(colW[:at])+pad, inner+1, b.size)
			b.out.Items = append(b.out.Items, sub.out.Items...)
			h = max(h, sub.y-rowTop+vpad)
			at += c.span
		}
		b.y = rowTop + max(h, vpad*2)
	}
	rule(len(g.rows))
	for i := range cols + 1 {
		if g.bars[i] {
			b.add(mdItem{Kind: mdBox, X: left + sumF(colW[:i]), Y: top, W: 1, H: b.y - top, Color: mdDim})
		}
	}
}
