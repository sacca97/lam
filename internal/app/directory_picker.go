package app

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// sessionDirectorySource is where a machine's home folder is known, to show
// paths under it as ~: this one's (localDirectorySource) or a host's
// (remoteLink).
type sessionDirectorySource interface {
	HomeDirectory() (string, error)
}

type localDirectorySource struct{}

// startDirectory is where new shells and sessions start by default: the
// current directory, but the home folder when that is the root (a window
// opened from the desktop starts there) or cannot be read.
func startDirectory() (string, error) {
	cwd, err := os.Getwd()
	if err == nil && cwd != "/" {
		return cwd, nil
	}
	if home, herr := os.UserHomeDir(); herr == nil && home != "" {
		return home, nil
	}
	return cwd, err
}
func (localDirectorySource) HomeDirectory() (string, error) { return os.UserHomeDir() }

func completeSessionDirs(input, base string) ([]string, error) {
	if input == "~" {
		if _, err := resolveSessionDir(input, base); err == nil {
			return []string{"~/"}, nil
		}
	}
	separator := string(filepath.Separator)
	separatorAt := strings.LastIndex(input, separator)
	dirPart, partial := "", input
	if separatorAt >= 0 {
		dirPart, partial = input[:separatorAt+1], input[separatorAt+1:]
	}
	parent, err := completionParent(dirPart, base)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil, err
	}
	prefix := dirPart
	matches := make([]string, 0)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), partial) {
			continue
		}
		if partial == "" && !strings.HasPrefix(input, ".") && strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		// The entry's type comes with the listing; only a link is followed,
		// to see whether it leads to a folder.
		switch {
		case entry.IsDir():
		case entry.Type()&fs.ModeSymlink != 0:
			info, err := os.Stat(filepath.Join(parent, entry.Name()))
			if err != nil || !info.IsDir() {
				continue
			}
		default:
			continue
		}
		matches = append(matches, prefix+entry.Name()+separator)
	}
	return matches, nil
}

// completionParent is the directory that dirPart, the typed path up to its
// last separator, names.
func completionParent(dirPart, base string) (string, error) {
	separator := string(filepath.Separator)
	parentInput := strings.TrimSuffix(dirPart, separator)
	if parentInput == "" && strings.HasPrefix(dirPart, separator) {
		parentInput = separator
	}
	if parentInput == "" {
		return base, nil
	}
	return resolveSessionDir(parentInput, base)
}

func nextUTF8(input []byte, at int) int {
	for at < len(input) && input[at]&0xc0 == 0x80 {
		at++
	}
	if at < len(input) {
		at++
		for at < len(input) && input[at]&0xc0 == 0x80 {
			at++
		}
	}
	return at
}

func shortenHomeWithDir(path, home string) string {
	if home == "" || home == "/" {
		return path
	}
	home = filepath.Clean(home)
	path = filepath.Clean(path)
	if path == home {
		return "~"
	}
	rel, err := filepath.Rel(home, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return path
	}
	return filepath.Join("~", rel)
}

func shortenHomePath(path string, source sessionDirectorySource) string {
	home, err := source.HomeDirectory()
	if err != nil || home == "" {
		return path
	}
	return shortenHomeWithDir(path, home)
}

// resolveSessionDir expands ~/ and resolves relative paths from the selected
// starting directory rather than from wherever LAM happens to be running.
func resolveSessionDir(input, base string) (string, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		input = base
	}
	var err error
	input, err = expandHomePath(input)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(input) {
		if base == "" {
			var err error
			base, err = os.Getwd()
			if err != nil {
				return "", err
			}
		}
		input = filepath.Join(base, input)
	}
	abs, err := filepath.Abs(input)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("%q is not an existing directory", input)
	}
	return abs, nil
}
