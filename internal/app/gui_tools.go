//go:build gui

package app

import (
	"errors"
	"fmt"
	"image"
	"path"
	"slices"
	"strings"

	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/layout"
)

// Which programs help with which files. The editor knows no language itself:
// it runs what is installed on the file's machine, and says what would help
// when nothing is.

// toolSet is what there is for a kind of file, the best first. The commands
// are words apart by blanks; {file} is the file's path.
type toolSet struct {
	kinds      string // endings, or whole names
	id         string // what the protocol calls the language; "" for the ending
	servers    []string
	formatters []string
	markers    string // files at the top of a project
}

const jsMarkers = "tsconfig.json jsconfig.json package.json"

var toolSets = []toolSet{
	{"tex sty cls ltx", "latex", []string{"texlab"}, []string{"texres fmt --stdin-filename {file} -", "tex-fmt --stdin", "latexindent -g /dev/null -"}, ".texlabroot texlabroot .latexmkrc latexmkrc"},
	{"bib", "bibtex", []string{"texlab"}, []string{"texres fmt --stdin-filename {file} -"}, ".texlabroot texlabroot .latexmkrc latexmkrc"},
	{"typ", "typst", []string{"tinymist lsp"}, []string{"typstyle"}, "typst.toml"},
	{"md markdown", "markdown", []string{"marksman server"}, []string{"prettier --stdin-filepath {file}"}, ".marksman.toml"},
	{"go", "go", []string{"gopls"}, []string{"goimports", "gofmt"}, "go.work go.mod"},
	{"mod", "go.mod", []string{"gopls"}, nil, "go.work go.mod"},
	{"c h", "c", []string{"clangd"}, []string{"clang-format --assume-filename={file}"}, "compile_commands.json compile_flags.txt .clangd"},
	{"cc cpp cxx hpp hh c++", "cpp", []string{"clangd"}, []string{"clang-format --assume-filename={file}"}, "compile_commands.json compile_flags.txt .clangd"},
	{"rs", "rust", []string{"rust-analyzer"}, []string{"rustfmt --edition 2021"}, "Cargo.toml"},
	{"py pyi", "python", []string{"basedpyright-langserver --stdio", "pyright-langserver --stdio", "pylsp", "jedi-language-server", "ruff server"}, []string{"ruff format --stdin-filename {file} -", "black -q --stdin-filename {file} -"}, "pyproject.toml setup.py setup.cfg requirements.txt"},
	{"js mjs cjs", "javascript", []string{"typescript-language-server --stdio", "vtsls --stdio"}, []string{"prettier --stdin-filepath {file}", "biome format --stdin-file-path={file}"}, jsMarkers},
	{"jsx", "javascriptreact", []string{"typescript-language-server --stdio", "vtsls --stdio"}, []string{"prettier --stdin-filepath {file}", "biome format --stdin-file-path={file}"}, jsMarkers},
	{"ts", "typescript", []string{"typescript-language-server --stdio", "vtsls --stdio"}, []string{"prettier --stdin-filepath {file}", "biome format --stdin-file-path={file}"}, jsMarkers},
	{"tsx", "typescriptreact", []string{"typescript-language-server --stdio", "vtsls --stdio"}, []string{"prettier --stdin-filepath {file}", "biome format --stdin-file-path={file}"}, jsMarkers},
	{"json jsonc", "", []string{"vscode-json-language-server --stdio"}, []string{"prettier --stdin-filepath {file}", "biome format --stdin-file-path={file}"}, "package.json"},
	{"css scss less", "", []string{"vscode-css-language-server --stdio"}, []string{"prettier --stdin-filepath {file}"}, "package.json"},
	{"html", "html", []string{"vscode-html-language-server --stdio"}, []string{"prettier --stdin-filepath {file}"}, "package.json"},
	{"yml yaml", "yaml", []string{"yaml-language-server --stdio"}, []string{"prettier --stdin-filepath {file}", "yamlfmt -in"}, ""},
	{"toml", "toml", []string{"taplo lsp stdio"}, []string{"taplo format -"}, ""},
	{"sh bash", "shellscript", []string{"bash-language-server start"}, []string{"shfmt -filename {file}"}, ""},
	{"lua", "lua", []string{"lua-language-server"}, []string{"stylua --stdin-filepath {file} -"}, ".luarc.json stylua.toml"},
	{"java", "java", []string{"jdtls"}, []string{"google-java-format -"}, "pom.xml build.gradle build.gradle.kts settings.gradle"},
	{"kt kts", "kotlin", []string{"kotlin-language-server"}, nil, "build.gradle build.gradle.kts settings.gradle.kts"},
	{"swift", "swift", []string{"sourcekit-lsp"}, []string{"swift-format"}, "Package.swift"},
	{"zig", "zig", []string{"zls"}, []string{"zig fmt --stdin"}, "build.zig"},
	{"rb", "ruby", []string{"ruby-lsp", "solargraph stdio"}, nil, "Gemfile"},
	{"cs", "csharp", []string{"csharp-ls"}, nil, "global.json"},
	{"php", "php", []string{"intelephense --stdio", "phpactor language-server"}, nil, "composer.json"},
	{"dart", "dart", []string{"dart language-server"}, nil, "pubspec.yaml"},
	{"hs", "haskell", []string{"haskell-language-server-wrapper --lsp"}, nil, "cabal.project stack.yaml"},
	{"nix", "nix", []string{"nixd", "nil"}, []string{"nixfmt"}, "flake.nix"},
	{"tf", "terraform", []string{"terraform-ls serve"}, []string{"terraform fmt -"}, ""},
	{"cmake cmakelists.txt", "cmake", []string{"cmake-language-server"}, []string{"gersemi -"}, "CMakePresets.json"},
	{"dockerfile containerfile", "dockerfile", []string{"docker-langserver --stdio"}, nil, ""},
}

// fileKinds are what a file may be listed under: its name and its ending.
func fileKinds(name string) []string {
	base := strings.ToLower(path.Base(name))
	kinds := []string{base}
	if ext := strings.TrimPrefix(path.Ext(base), "."); ext != "" && "."+ext != base {
		kinds = append(kinds, ext)
	}
	return kinds
}

// fileTools is what there is for a file on its machine.
type fileTools struct {
	kind      string // what the file is listed under
	id        string
	root      string // the project's folder
	server    []string
	formatter []string
	chosen    bool     // the formatter was typed in: it goes before the server's
	missing   []string // the servers that would do, when none is installed
	old       string   // the host's lam is too old, and says so
}

// lookForTools finds the programs for a file that its machine has.
func lookForTools(c *lamClient, file string, custom []editorTool) *fileTools {
	kinds := fileKinds(file)
	t := &fileTools{kind: kinds[len(kinds)-1], root: path.Dir(file)}
	var set toolSet
	for _, s := range toolSets {
		if slices.ContainsFunc(strings.Fields(s.kinds), func(k string) bool { return slices.Contains(kinds, k) }) {
			set = s
			break
		}
	}
	if t.id = set.id; t.id == "" {
		t.id = t.kind
	}
	servers, formatters := set.servers, set.formatters
	for _, e := range custom {
		if !slices.Contains(kinds, e.Kind) {
			continue
		}
		if e.Server != "" {
			servers = []string{e.Server}
		}
		if e.Formatter != "" {
			formatters, t.chosen = []string{e.Formatter}, true
		}
	}
	req := findToolsRequest{File: file, Markers: strings.Fields(set.markers)}
	for _, cmd := range slices.Concat(servers, formatters) {
		if w := commandWords(cmd); len(w) > 0 {
			req.Names = append(req.Names, w[0])
		}
	}
	found, err := c.FindTools(req)
	if err != nil {
		var old errOldServer
		if errors.As(err, &old) {
			t.old = old.Error()
		}
		return t
	}
	t.root = found.Root
	first := func(cmds []string) []string {
		for _, cmd := range cmds {
			if w := commandWords(cmd); len(w) > 0 && slices.Contains(found.Names, w[0]) {
				for i := range w {
					w[i] = strings.ReplaceAll(w[i], "{file}", file)
				}
				return w
			}
		}
		return nil
	}
	if t.server = first(servers); t.server == nil {
		for _, cmd := range servers {
			if w := commandWords(cmd); len(w) > 0 {
				t.missing = append(t.missing, w[0])
			}
		}
	}
	t.formatter = first(formatters)
	return t
}

// commandWords splits a command as a shell would, quotes and all, and runs
// nothing of it.
func commandWords(s string) (words []string) {
	var b strings.Builder
	in, quote := false, rune(0)
	esc := false
	for _, r := range s {
		switch {
		case esc:
			b.WriteRune(r)
			esc = false
		case r == '\\' && quote != '\'':
			esc, in = true, true
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '"' || r == '\''):
			quote, in = r, true
		case quote == 0 && (r == ' ' || r == '\t'):
			if in {
				words = append(words, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteRune(r)
			in = true
		}
	}
	if in {
		words = append(words, b.String())
	}
	return words
}

// Whether a project's tools may run. Some run code of the project (a build
// script, a plugin its settings name), so each project is asked about once.

func (p *previewPane) projectKey() string { return p.host + ":" + p.code.tools.root }

func (p *previewPane) trusted(g *guiApp) (yes, asked bool) {
	if p.code.tools == nil {
		return false, true
	}
	yes, asked = g.settings.EditorProjects[p.projectKey()]
	return yes, asked
}

func (p *previewPane) asksTrust(g *guiApp) bool {
	if !p.editable() || p.code.tools == nil {
		return false
	}
	want := p.code.tools.server != nil && !g.settings.NoLanguageServers || p.code.wantFormat
	_, asked := p.trusted(g)
	return want && !asked
}

func (p *previewPane) layoutTrust(g *guiApp, gtx layout.Context, r image.Rectangle) {
	g.barFill(gtx, r)
	t := p.code.tools
	names := []string{}
	for _, c := range [][]string{t.server, t.formatter} {
		if len(c) > 0 && !slices.Contains(names, c[0]) {
			names = append(names, c[0])
		}
	}
	cy := (r.Min.Y + r.Max.Y) / 2
	x := r.Max.X - gtx.Dp(12)
	w, no := g.button(gtx, clickID{name: "trust-no"}, "No", image.Pt(x, cy), true, btnToast)
	x -= w + gtx.Dp(8)
	w, yes := g.button(gtx, clickID{name: "trust-yes"}, "Allow", image.Pt(x, cy), true, btnToast)
	x -= w + gtx.Dp(8)
	where := shortenHomePath(t.root, g.sourceFor(p.host))
	if p.host != "" {
		where += " on " + p.host
	}
	g.drawTextMid(gtx, image.Pt(r.Min.X+gtx.Dp(18), cy), g.th.SmallSize, font.Medium, g.th.Text,
		fmt.Sprintf("Run %s in %s? They may run the project's own code.", strings.Join(names, " and "), where), x-r.Min.X-gtx.Dp(18))
	if yes || no {
		p.trust(g, yes)
	}
}

func (p *previewPane) trust(g *guiApp, yes bool) {
	projects := map[string]bool{}
	for k, v := range g.settings.EditorProjects {
		projects[k] = v
	}
	projects[p.projectKey()] = yes
	g.settings.EditorProjects = projects
	saveSettings(g.settings)
	format := p.code.wantFormat
	p.code.wantFormat = false
	if !yes {
		return
	}
	p.startServer(g)
	if format {
		p.formatNow(g)
	}
}

// Formatting.

// canFormat is whether something is there to format the text, allowed to.
func (p *previewPane) canFormat(g *guiApp) bool {
	yes, _ := p.trusted(g)
	return yes && p.editable() && (p.code.tools.formatter != nil || p.code.srv.can("documentFormattingProvider"))
}

// formatNow formats on demand, and asks for what it takes.
func (p *previewPane) formatNow(g *guiApp) {
	t := p.code.tools
	if !p.editable() || t == nil {
		return
	}
	yes, asked := p.trusted(g)
	switch {
	case t.formatter == nil && !p.code.srv.can("documentFormattingProvider"):
		g.say("Nothing here formats %s files%s", t.kind, p.installHint(true))
	case !asked:
		p.code.wantFormat = true
	case !yes:
		g.openToolsFor(p)
	default:
		p.format(g, nil)
	}
}

func (p *previewPane) installHint(formatter bool) string {
	for _, s := range toolSets {
		if !slices.Contains(strings.Fields(s.kinds), p.code.tools.kind) {
			continue
		}
		cmds := s.servers
		if formatter && len(s.formatters) > 0 {
			cmds = s.formatters
		}
		names := []string{}
		for _, c := range cmds {
			names = append(names, commandWords(c)[0])
		}
		if len(names) == 0 {
			break
		}
		where := ""
		if p.host != "" {
			where = " on " + p.host
		}
		return ": install " + strings.Join(names, " or ") + where
	}
	return ""
}

// format puts the text in the shape its tool gives it, and then runs then,
// also when that did not work.
func (p *previewPane) format(g *guiApp, then func()) {
	p.code.formats++
	t, d, seq, n := p.code.tools, p.doc, p.ed.seq, p.code.formats
	done := func(text string, err error) {
		switch {
		case p.doc != d || p.code.formats != n:
			return
		case err != nil:
			p.ed.note = "Not formatted: " + err.Error()
			if then == nil {
				g.say("Not formatted: %v", err)
			}
		case p.ed.seq == seq: // what is typed meanwhile stays as it is
			p.ed.sealed = true
			p.setText(text)
			p.ed.note = "Formatted"
		}
		if then != nil {
			then()
		}
	}
	byTool := func() {
		req, text := toolRequest{Argv: t.formatter, Dir: path.Dir(p.path)}, d.text()
		go func() {
			c, err := g.clientFor(p.host)
			var res toolResult
			if err == nil {
				res, err = c.RunTool(req, []byte(text))
			}
			switch {
			case err != nil:
			case res.Code != 0:
				err = fmt.Errorf("%s: %s", path.Base(req.Argv[0]), firstLine(res.Err))
			case res.Out == "" && strings.TrimSpace(text) != "":
				err = fmt.Errorf("%s gave nothing back", path.Base(req.Argv[0]))
			}
			g.onUI(func() { done(strings.ReplaceAll(res.Out, "\r\n", "\n"), err) })
		}()
	}
	if t.formatter != nil && (t.chosen || !p.code.srv.can("documentFormattingProvider")) {
		byTool()
		return
	}
	p.formatByServer(func(text string, err error) {
		if (err != nil || text == d.text()) && t.formatter != nil {
			byTool()
			return
		}
		done(text, err)
	})
}

// toolLabel is what helps with the file, as the status line says it.
func (p *previewPane) toolLabel(g *guiApp) string {
	t, s := p.code.tools, p.code.srv
	yes, asked := p.trusted(g)
	switch {
	case t == nil:
		return ""
	case s != nil && s.ready && s.progress != "":
		return s.name + ": " + s.progress
	case s != nil && s.ready:
		return s.name
	case s != nil:
		return s.name + " is starting…"
	case p.code.stopped != "":
		return p.code.stopped + " stopped"
	case t.server != nil && asked && !yes:
		return "Tools off for this project"
	case t.server != nil && g.settings.NoLanguageServers:
		return "Language servers off"
	case len(t.missing) > 0:
		return t.missing[0] + " is not installed"
	case t.formatter != nil:
		return path.Base(t.formatter[0])
	}
	return ""
}

// toolsDialog chooses the programs for a kind of file.
type toolsDialog struct {
	dialogFrame
	fields [3]textField // kind, server, formatter
	at     int
	note   string
	p      *previewPane
	from   dialog // the settings, to go back to
}

func (g *guiApp) openToolsFor(p *previewPane) {
	t := p.code.tools
	d := &toolsDialog{p: p, at: 1}
	d.fill(g, t.kind)
	switch yes, asked := p.trusted(g); {
	case asked && !yes:
		d.note = "Tools may not run in this project. Saving allows them."
	case t.server == nil && len(t.missing) > 0:
		d.note = "Not installed" + strings.TrimPrefix(p.installHint(false), ":")
		d.note = strings.Replace(d.note, "installed install", "installed: install", 1)
	}
	g.overlay = d
}

const toolsRowLabel = "Tools for a kind of file"

// editTools opens the choice from the settings.
func (g *guiApp) editTools(kind string) {
	d := &toolsDialog{from: g.dlg()}
	d.fill(g, kind)
	if kind != "" {
		d.at = 1
	}
	g.overlay = d
}

func (d *toolsDialog) fill(g *guiApp, kind string) {
	d.fields[0].set(kind)
	for _, e := range g.settings.EditorTools {
		if e.Kind == kind {
			d.fields[1].set(e.Server)
			d.fields[2].set(e.Formatter)
		}
	}
}

// usual is what lam looks for by itself.
func (d *toolsDialog) usual() (server, formatter string) {
	kind := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(d.fields[0].String())), ".")
	for _, s := range toolSets {
		if slices.Contains(strings.Fields(s.kinds), kind) {
			return strings.Join(s.servers, ", or "), strings.Join(s.formatters, ", or ")
		}
	}
	return "", ""
}

func (d *toolsDialog) layout(g *guiApp, gtx layout.Context) {
	rowH, labelH, fh := gtx.Dp(64), gtx.Dp(22), gtx.Dp(36)
	server, formatter := d.usual()
	or := func(usual, none string) string {
		if usual == "" {
			return none
		}
		return usual
	}
	g.layoutCard(gtx, &d.dialogFrame, card{
		title: toolsRowLabel, ok: "Save", cancel: "Cancel", wide: true, note: d.note, quiet: true, contentH: 3*rowH + gtx.Dp(4),
		body: []string{"They run on the machine the file is on, where they must be installed."},
		onOK: func() { d.confirm(g) },
		content: func(at image.Point, w int, _ image.Rectangle) {
			for i, f := range []struct{ label, hint string }{
				{"File ending", "py"},
				{"Language server, for errors, completion and more", or(server, "a command, such as my-server --stdio")},
				{"Formatter, which reads the text and writes it back; {file} is its path", or(formatter, "a command")},
			} {
				y := at.Y + i*rowH
				g.drawTextMid(gtx, image.Pt(at.X+gtx.Dp(2), y+labelH/2), g.th.TinySize, font.Medium, g.th.TextDim, f.label, w)
				r := image.Rect(at.X, y+labelH, at.X+w, y+labelH+fh)
				border := g.th.Border
				if i == d.at {
					border = g.th.Accent
				}
				g.surface(gtx, r, radMd, g.th.Surface, border)
				if g.fieldText(gtx, &d.fields[i], image.Rect(r.Min.X+gtx.Dp(10), r.Min.Y, r.Max.X-gtx.Dp(10), r.Max.Y), g.th.UISize, f.hint, i == d.at) {
					d.at = i
				}
			}
		},
	})
}

func (d *toolsDialog) key(g *guiApp, _ layout.Context, ev key.Event) {
	switch {
	case isEnter(ev):
		d.confirm(g)
	case ev.Name == key.NameTab && ev.Modifiers.Contain(key.ModShift), ev.Name == key.NameUpArrow:
		d.at = (d.at + 2) % 3
	case ev.Name == key.NameTab, ev.Name == key.NameDownArrow:
		d.at = (d.at + 1) % 3
	default:
		d.fields[d.at].key(ev)
	}
}

func (d *toolsDialog) text(_ *guiApp, s string) { d.fields[d.at].insert(s) }

func (d *toolsDialog) escape(g *guiApp) bool {
	if d.from != nil {
		g.overlay = d.from
	}
	return d.from != nil
}

func (d *toolsDialog) confirm(g *guiApp) {
	get := func(i int) string { return strings.TrimSpace(d.fields[i].String()) }
	e := editorTool{Kind: strings.TrimPrefix(strings.ToLower(get(0)), "."), Server: get(1), Formatter: get(2)}
	if e.Kind == "" {
		d.note, d.at = "Say which files: the ending of their names", 0
		return
	}
	tools := slices.DeleteFunc(slices.Clone(g.settings.EditorTools), func(o editorTool) bool { return o.Kind == e.Kind })
	if e.Server != "" || e.Formatter != "" {
		tools = append(tools, e)
		slices.SortFunc(tools, func(a, b editorTool) int { return strings.Compare(a.Kind, b.Kind) })
	}
	g.settings.EditorTools = tools
	saveSettings(g.settings)
	if p := d.p; p != nil && p.code.tools != nil {
		if yes, asked := p.trusted(g); asked && !yes {
			p.trust(g, true)
		}
	}
	g.overlay = nil
	if d.from != nil {
		g.overlay = d.from
	}
	g.wake()
	if p := g.preview; p != nil && p.doc != nil && p.doc.editable {
		p.lookAgain(g)
	}
}
