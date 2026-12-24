package app

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"fmt"
	"strings"

	gh "go.mitchellh.com/libghostty"
	"go.mitchellh.com/libghostty/sys/png"
)

// Pictures in a terminal, by Kitty's graphics protocol. A program sends them
// in its output like any text, so they reach the windows by themselves; the
// host's emulator answers whether the protocol is spoken, and keeps the
// pictures for the windows that attach later.

const (
	// termImageBytes bounds the pictures a terminal keeps, as pixels.
	termImageBytes = 64 << 20
	// snapshotImageBytes bounds those sent to a window that attaches.
	snapshotImageBytes = 24 << 20
)

func init() {
	_ = gh.SysSetDecodePng(png.Decode)
}

// enableImages lets a terminal keep pictures. Only those in the output
// itself: a file's name would mean nothing on the machine of a window far
// away, and a program told so sends the picture.
func enableImages(t *gh.Terminal, cols, rows int) {
	limit := uint64(termImageBytes)
	_ = t.SetKittyImageStorageLimit(&limit)
	_ = t.SetKittyImageMediumFile(false)
	_ = t.SetKittyImageMediumTempFile(nil)
	_ = t.SetKittyImageMediumSharedMem(false)
	_ = t.Resize(uint16(cols), uint16(rows), cellPixelsX, cellPixelsY) // how many cells a picture takes
}

// rgbaPixels are a picture's pixels as 8-bit RGBA, not premultiplied, or nil.
func rgbaPixels(info *gh.KittyGraphicsImageInfo) []byte {
	n := int(info.Width) * int(info.Height)
	size := map[gh.KittyImageFormat]int{
		gh.KittyImageFormatRGBA: 4, gh.KittyImageFormatRGB: 3, gh.KittyImageFormatGrayAlpha: 2, gh.KittyImageFormatGray: 1,
	}[info.Format]
	if info.DataPending || size == 0 || n == 0 || len(info.Data) < n*size {
		return nil
	}
	out := make([]byte, n*4)
	if size == 4 {
		copy(out, info.Data)
		return out
	}
	for i := range n {
		p, q := info.Data[i*size:i*size+size:i*size+size], out[i*4:i*4+4:i*4+4]
		switch size {
		case 3:
			q[0], q[1], q[2], q[3] = p[0], p[1], p[2], 255
		case 2:
			q[0], q[1], q[2], q[3] = p[0], p[0], p[0], p[1]
		case 1:
			q[0], q[1], q[2], q[3] = p[0], p[0], p[0], 255
		}
	}
	return out
}

// snapshotImages are the pictures on the screen as output that puts them
// there again, with the cursor left where it is. h.mu must be held.
func (h *hostSession) snapshotImages() string {
	kg, err := h.term.KittyGraphics()
	if err != nil || kg == nil {
		return ""
	}
	it, err := gh.NewKittyGraphicsPlacementIterator()
	if err != nil {
		return ""
	}
	defer it.Close()
	if kg.PlacementIterator(it) != nil {
		return ""
	}
	if origin, err := h.term.Mode(gh.ModeOrigin); err != nil || origin {
		return "" // places would be counted from the scrolling region
	}
	var b strings.Builder
	sent, total := map[uint32]bool{}, 0
	for it.Next() {
		p, err := it.Info()
		if err != nil {
			continue
		}
		img := kg.Image(p.ImageID)
		if img == nil {
			continue
		}
		place := fmt.Sprintf("a=p,q=2,C=1,i=%d,p=%d", p.ImageID, p.PlacementID)
		at := ""
		if p.IsVirtual {
			// Shown where the text has its placeholders.
			place += fmt.Sprintf(",U=1,c=%d,r=%d", p.Columns, p.Rows)
		} else {
			r, err := it.RenderInfo(img, h.term)
			if err != nil || !r.ViewportVisible || r.ViewportCol < 0 || r.PixelHeight == 0 {
				continue
			}
			row, sy, sh, yoff, rows := int(r.ViewportRow), int(r.SourceY), int(r.SourceHeight), int(p.YOffset), int(r.GridRows)
			if row < 0 { // the part that scrolled off stays off
				cut := -row*cellPixelsY - yoff
				skip := min(max(0, cut*sh/int(r.PixelHeight)), sh-1)
				sy, sh, yoff, rows, row = sy+skip, sh-skip, 0, rows+row, 0
			}
			if rows <= 0 {
				continue
			}
			at = fmt.Sprintf("\x1b[%d;%dH", row+1, r.ViewportCol+1)
			place += fmt.Sprintf(",x=%d,y=%d,w=%d,h=%d,X=%d,Y=%d,z=%d", r.SourceX, sy, r.SourceWidth, sh, p.XOffset, yoff, p.Z)
			if p.Columns != 0 || p.Rows != 0 || rows != int(r.GridRows) {
				place += fmt.Sprintf(",c=%d,r=%d", r.GridCols, rows)
			}
		}
		if !sent[p.ImageID] {
			info, err := img.Info()
			if err != nil {
				continue
			}
			if total += int(info.Width) * int(info.Height) * 4; total > snapshotImageBytes {
				break
			}
			px := rgbaPixels(info)
			if px == nil {
				continue
			}
			sent[p.ImageID] = true
			writeImage(&b, info, px)
		}
		b.WriteString(at + "\x1b_G" + place + "\x1b\\")
	}
	if b.Len() == 0 {
		return ""
	}
	return "\x1b7" + b.String() + "\x1b8"
}

// writeImage sends a picture without showing it.
func writeImage(b *strings.Builder, info *gh.KittyGraphicsImageInfo, px []byte) {
	var z bytes.Buffer
	w, _ := zlib.NewWriterLevel(&z, zlib.BestSpeed)
	_, _ = w.Write(px)
	_ = w.Close()
	data := base64.StdEncoding.EncodeToString(z.Bytes())
	head := fmt.Sprintf("a=t,q=2,i=%d,f=32,s=%d,v=%d,o=z,", info.ID, info.Width, info.Height)
	const chunk = 4096
	for len(data) > 0 {
		n := min(chunk, len(data))
		more := 0
		if n < len(data) {
			more = 1
		}
		fmt.Fprintf(b, "\x1b_G%sm=%d;%s\x1b\\", head, more, data[:n])
		head, data = "", data[n:]
	}
}
