//go:build gui

package app

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"golang.org/x/image/font/sfnt"
)

// The monospaced families installed, for the terminal's font setting. On
// Linux fontconfig knows them; elsewhere the font folders are read, which
// takes the names and one flag from each file.

// bundledFontName is what the settings call the font built into lam.
const bundledFontName = "JetBrains Mono"

// monoFamilies lists them by name, without the bundled one.
func monoFamilies() []string {
	var names []string
	if runtime.GOOS == "linux" || runtime.GOOS == "freebsd" {
		for _, spacing := range []string{":spacing=100:lang=en", ":spacing=90:lang=en"} { // one width, and one with double-width characters
			out, err := runFontTool("fc-list", "-f", "%{family[0]}\n", spacing)
			if err != nil {
				continue
			}
			names = append(names, strings.Split(string(out), "\n")...)
		}
	} else {
		for name := range scannedMono() {
			names = append(names, name)
		}
	}
	names = slices.DeleteFunc(names, func(n string) bool {
		return strings.TrimSpace(n) == "" || strings.Contains(n, "Emoji") || strings.HasPrefix(n, ".") || n == bundledFontName
	})
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return slices.Compact(names)
}

// installedMono is a family's files in each style, if it is installed.
func installedMono(family string) ([4]*fontFile, bool) {
	if runtime.GOOS == "linux" || runtime.GOOS == "freebsd" {
		return fcMonoFiles(family)
	}
	var files [4]*fontFile
	found, ok := scannedMono()[family]
	if !ok {
		return files, false
	}
	for s, f := range found {
		if f.path != "" {
			files[s] = loadFontFile(f.path, f.index)
		}
	}
	return files, files[styleRegular] != nil
}

// fontPlace is a font in a file.
type fontPlace struct {
	path  string
	index int
}

// scannedMono reads the font folders, once.
var scannedMono = sync.OnceValue(func() map[string][4]fontPlace {
	home, _ := os.UserHomeDir()
	return scanMono([]string{"/System/Library/Fonts", "/Library/Fonts", filepath.Join(home, "Library", "Fonts")})
})

func scanMono(dirs []string) map[string][4]fontPlace {
	found := map[string][4]fontPlace{}
	for _, dir := range dirs {
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil //nolint:nilerr // a folder that cannot be read has no fonts for us
			}
			switch strings.ToLower(filepath.Ext(path)) {
			case ".ttf", ".otf", ".ttc", ".otc":
				readMono(path, found)
			}
			return nil
		})
	}
	for name, f := range found {
		if f[styleRegular].path == "" {
			delete(found, name)
		}
	}
	return found
}

// readMono adds the monospaced fonts of a file, by family and style.
func readMono(path string, found map[string][4]fontPlace) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	c, err := sfnt.ParseCollectionReaderAt(file)
	if err != nil {
		return
	}
	for i := range c.NumFonts() {
		f, err := c.Font(i)
		if err != nil || f.PostTable() == nil || !f.PostTable().IsFixedPitch {
			continue
		}
		name := func(ids ...sfnt.NameID) string {
			for _, id := range ids {
				if s, err := f.Name(nil, id); err == nil && s != "" {
					return s
				}
			}
			return ""
		}
		family := name(sfnt.NameIDTypographicFamily, sfnt.NameIDFamily)
		style := strings.ToLower(name(sfnt.NameIDTypographicSubfamily, sfnt.NameIDSubfamily))
		slot := styleRegular
		switch style {
		case "regular", "roman", "book", "":
		case "bold":
			slot = styleBold
		case "italic", "oblique", "regular italic":
			slot = styleItalic
		case "bold italic", "bold oblique":
			slot = styleBoldItalic
		default: // light, medium and so on
			continue
		}
		places := found[family]
		if places[slot].path == "" {
			places[slot] = fontPlace{path, i}
			found[family] = places
		}
	}
}
