//go:build gui

package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

// Saving. Nothing typed is lost: a file changed by something else is never
// overwritten without asking, a changed text is not closed without asking,
// and what is not saved yet is kept as a draft in case the window goes.

const (
	draftDelay     = time.Second
	formatPatience = 5 * time.Second // then a save goes on without its formatter
)

// save writes the text to its file, and then runs then.
func (p *previewPane) save(g *guiApp, then func()) {
	switch {
	case p.doc == nil || !p.doc.editable || p.ed.saving:
		return
	case !p.dirty() && !p.ed.force:
		if then != nil {
			then()
		}
		return
	}
	if g.settings.FormatOnSave && p.canFormat(g) {
		once := false
		write := func() {
			if !once {
				once = true
				p.write(g, then)
			}
		}
		p.format(g, write)
		time.AfterFunc(formatPatience, func() {
			g.onUI(func() {
				if !once {
					p.code.formats++ // what it still says is too late
					write()
				}
			})
		})
		return
	}
	p.write(g, then)
}

func (p *previewPane) saveNow(g *guiApp) { p.save(g, nil) }

func (p *previewPane) write(g *guiApp, then func()) {
	if p.ed.saving {
		return
	}
	e, d := &p.ed, p.doc
	data, text, rev := d.bytes(), d.text(), e.rev
	req := writeFileRequest{Path: p.path, Base: e.base, Force: e.force}
	e.saving, e.note = true, ""
	p.loads++ // a look at the file from before it is about another
	p.busy = false
	go func() {
		c, err := g.clientFor(p.host)
		var a writeFileAnswer
		if err == nil {
			a, err = c.WriteFile(req, data)
		}
		g.onUI(func() {
			e.saving = false
			p.looked = time.Now()
			switch {
			case err != nil:
				g.say("%s is not saved: %v", path.Base(p.path), err)
				return
			case a.Conflict:
				p.changedUnder(g)
				return
			}
			e.base, e.baseText, e.savedRev, e.force, e.theirs = textHash(data), text, rev, false, nil
			d.info, p.bad = a.Info, fileInfo{}
			e.note = "Saved"
			p.toldSaved(text)
			p.keepDraft(g)
			if then != nil && !p.dirty() {
				then()
			}
		})
	}()
}

// changedUnder reads the file a save did not overwrite.
func (p *previewPane) changedUnder(g *guiApp) {
	go func() {
		c, err := g.clientFor(p.host)
		if err == nil {
			_, err = c.StatPath(p.path)
		}
		g.onUI(func() {
			if err != nil && (errors.Is(err, fs.ErrNotExist) || strings.Contains(err.Error(), "no such file") || strings.Contains(err.Error(), "does not exist")) {
				p.ed.force = true
				g.say("%s was deleted. Save again to write it anew.", path.Base(p.path))
				return
			}
			p.load(g)
		})
	}()
}

// arrive is a file just read: the first time, or because it changed.
func (p *previewPane) arrive(g *guiApp, doc *previewDoc, kept *draft) {
	e := &p.ed
	if p.doc == nil || !p.doc.editable || doc == nil {
		p.show(doc)
		if doc != nil && doc.editable {
			p.startEditor()
			p.takeDraft(g, kept)
			p.startCode(g)
		}
		return
	}
	switch text := doc.text(); {
	case doc.hash == e.base: // only its time changed
		p.doc.info = doc.info
	case doc.editable && !p.dirty(), doc.editable && text == p.doc.text():
		p.adopt(doc)
	case p.dirty():
		e.theirs = doc
		p.doc.info = doc.info
	default:
		p.setCaret(docPos{})
		p.leaveCode()
		p.show(doc)
	}
	p.bad = fileInfo{}
}

// adopt makes the file as it now is the one edited. The caret stays where it
// was, and what was there can still be got back.
func (p *previewPane) adopt(doc *previewDoc) {
	e, d := &p.ed, p.doc
	p.setText(doc.text())
	d.info, d.hash, d.bom, d.crlf, d.data, d.tex, d.files = doc.info, doc.hash, doc.bom, doc.crlf, doc.data, doc.tex, doc.files
	e.base, e.baseText, e.savedRev, e.theirs, e.force = doc.hash, doc.text(), e.rev, nil, false
	e.seq++ // a page on its way is of the old text
	e.pageRev = e.seq
	p.newPage()
}

// layoutChanged asks what to do with a file that changed under the edits.
func (p *previewPane) layoutChanged(g *guiApp, gtx layout.Context, r image.Rectangle) {
	g.barFill(gtx, r)
	cy := (r.Min.Y + r.Max.Y) / 2
	x := r.Max.X - gtx.Dp(12)
	btn := func(name, label string, kind buttonKind) bool {
		w, hit := g.button(gtx, clickID{name: name}, label, image.Pt(x, cy), true, kind)
		x -= w + gtx.Dp(8)
		return hit
	}
	mine, theirs := btn("changed-mine", "Keep mine", btnToast), btn("changed-theirs", "Take the file's", btnToast)
	merge := p.ed.theirs.editable && btn("changed-merge", "Put both together", btnToast)
	g.drawTextMid(gtx, image.Pt(r.Min.X+gtx.Dp(18), cy), g.th.SmallSize, font.Medium, g.th.Text, "The file changed while you were editing", x-r.Min.X-gtx.Dp(18))
	switch {
	case mine:
		p.keepMine()
	case theirs:
		p.takeTheirs(g)
	case merge:
		p.merge(g)
	}
}

func (p *previewPane) keepMine() {
	e := &p.ed
	e.base, e.force = e.theirs.hash, e.theirs.cut
	if e.theirs.editable {
		e.baseText = e.theirs.text()
	}
	e.theirs = nil
}

func (p *previewPane) takeTheirs(g *guiApp) {
	doc := p.ed.theirs
	if !doc.editable {
		p.leaveCode()
		p.ed = editor{}
		p.show(doc)
		dropDraft(p.host, p.path)
		return
	}
	p.adopt(doc)
	p.keepDraft(g)
}

func (p *previewPane) merge(g *guiApp) {
	doc := p.ed.theirs
	lines, clashes := mergeLines(strings.Split(p.ed.baseText, "\n"), p.doc.lines, doc.lines)
	p.adopt(doc)
	n := len(p.ed.undo)
	p.setText(strings.Join(lines, "\n"))
	if n > 0 && len(p.ed.undo) > n { // one step back to what it was
		p.ed.undo[n].more = true
	}
	if clashes == 0 {
		p.ed.note = "Both changes are in. Not saved yet."
		return
	}
	g.say("Both changed the same lines in %d places: they are between <<<<<<< and >>>>>>>", clashes)
	for i, l := range p.doc.lines {
		if strings.HasPrefix(l, "<<<<<<< yours") {
			p.goTo(docPos{i, 0})
			break
		}
	}
}

func (g *guiApp) barFill(gtx layout.Context, r image.Rectangle) {
	c := g.th.Accent
	c.A = 26
	paint.FillShape(gtx.Ops, c, clip.Rect(r).Op())
}

// Leaving.

// setPreview puts a preview in the place of the one shown.
func (g *guiApp) setPreview(p *previewPane) {
	if old := g.preview; old != nil && old != p {
		old.leaveCode()
	}
	g.preview = p
}

// leavePreview runs then, once what was edited is saved or not wanted.
func (g *guiApp) leavePreview(then func()) {
	p := g.preview
	if p == nil || !p.dirty() {
		then()
		return
	}
	g.overlay = &unsavedDialog{p: p, then: then}
	g.wake()
}

type unsavedDialog struct {
	dialogFrame
	p    *previewPane
	then func()
}

func (d *unsavedDialog) layout(g *guiApp, gtx layout.Context) {
	g.layoutCard(gtx, &d.dialogFrame, card{
		title: "Save the changes?", ok: "Save", alt: "Don't save", cancel: "Cancel",
		body: []string{fmt.Sprintf("%s has changes that are not saved.", path.Base(d.p.path))},
		onOK: func() { d.confirm(g) },
		onAlt: func() {
			g.closeDialog()
			d.p.ed.savedRev = d.p.ed.rev
			dropDraft(d.p.host, d.p.path)
			d.then()
		},
	})
}

func (d *unsavedDialog) key(g *guiApp, _ layout.Context, ev key.Event) {
	if isEnter(ev) {
		d.confirm(g)
	}
}

func (d *unsavedDialog) confirm(g *guiApp) {
	g.closeDialog()
	if d.p.ed.theirs != nil {
		if g.selected != d.p.ref {
			g.selectSession(d.p.ref) // where the question is
		}
		g.say("%s changed meanwhile: choose what to keep first", path.Base(d.p.path))
		return
	}
	d.p.save(g, d.then)
}

// Drafts.

// draft is a text that was not saved, and what it was made from.
type draft struct {
	Host     string `json:"host,omitempty"`
	Path     string `json:"path"`
	Base     string `json:"base"`
	BaseText string `json:"baseText"`
	Text     string `json:"text"`
}

func draftsDir() string { return filepath.Join(stateDir(), "drafts") }

func draftFile(host, file string) string {
	return filepath.Join(draftsDir(), textHash([]byte(host + "\x00" + file))[:32]+".json")
}

// draftWork writes drafts one after the other, off the window's goroutine.
var draftWork = func() chan func() {
	ch := make(chan func(), 64)
	go func() {
		for f := range ch {
			f()
		}
	}()
	return ch
}()

// flushDrafts waits for the drafts to be written.
func flushDrafts() {
	done := make(chan struct{})
	draftWork <- func() { close(done) }
	<-done
}

func dropDraft(host, file string) {
	name := draftFile(host, file)
	draftWork <- func() { _ = os.Remove(name) }
}

// keepDraft writes the draft of the text, or removes it when all is saved.
func (p *previewPane) keepDraft(_ *guiApp) {
	p.ed.drafted = p.ed.rev
	if !p.dirty() {
		dropDraft(p.host, p.path)
		return
	}
	d := draft{Host: p.host, Path: p.path, Base: p.ed.base, BaseText: p.ed.baseText, Text: p.doc.text()}
	name := draftFile(p.host, p.path)
	draftWork <- func() {
		data, err := json.Marshal(d)
		if err == nil {
			err = os.MkdirAll(draftsDir(), 0o700)
		}
		if err == nil {
			err = writeFileAtomic(name, data, 0o600)
		}
		if err != nil {
			logEvent("draft of %s: %v", d.Path, err)
		}
	}
}

func readDraft(host, file string) *draft {
	return loadDraft(draftFile(host, file))
}

func loadDraft(name string) *draft {
	data, err := os.ReadFile(name)
	var d draft
	if err != nil || json.Unmarshal(data, &d) != nil || d.Path == "" {
		return nil
	}
	return &d
}

// takeDraft goes on with what was not saved the last time.
func (p *previewPane) takeDraft(g *guiApp, d *draft) {
	if d == nil || d.Text == p.doc.text() {
		return
	}
	doc, e := p.doc, &p.ed
	fresh := *doc
	fresh.lines = append([]string(nil), doc.lines...)
	if d.Base != doc.hash {
		// The file is another by now: the draft is put against it as if it had
		// changed while it was edited.
		e.base, e.baseText = d.Base, d.BaseText
		e.theirs = &fresh
	}
	p.setText(d.Text)
	p.setCaret(docPos{})
	e.follow = false
	e.drafted = e.rev
	g.sayAction(&toastAction{label: "Discard", run: func() {
		if p.doc == doc && g.preview == p {
			p.adopt(&fresh)
			p.keepDraft(g)
		}
	}}, "Changes to %s that were not saved are back", path.Base(p.path))
}

// offerDrafts says which files of a machine have changes not saved.
func (g *guiApp) offerDrafts(host string) {
	go func() {
		names, _ := filepath.Glob(filepath.Join(draftsDir(), "*.json"))
		for _, name := range names {
			d := loadDraft(name)
			if d == nil || d.Host != host {
				continue
			}
			g.onUI(func() {
				if p := g.preview; p != nil && p.host == d.Host && p.path == d.Path {
					return
				}
				g.sayAction(&toastAction{label: "Open", run: func() {
					ref := g.selected
					if ref.Host != d.Host {
						g.say("Select a session on that machine first")
						return
					}
					g.openPreview(ref, d.Path, 0)
				}}, "%s has changes that were not saved", path.Base(d.Path))
			})
		}
	}()
}

// shutEditor keeps what is not saved, as the window goes.
func (g *guiApp) shutEditor() {
	if p := g.preview; p != nil && p.dirty() {
		p.keepDraft(g)
	}
	flushDrafts()
	g.stopServers()
}
