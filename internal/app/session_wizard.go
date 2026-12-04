package app

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// sessionWizard is the new-session form: the folder a shell starts in. An
// agent is run in that shell like anywhere else. busy is set while the
// folder is resolved or the session is created in the background.
type sessionWizard struct {
	host              string                 // the remote machine the session is for; empty for this one
	src               sessionDirectorySource // where its folders are browsed; nil means the default
	sessions          []sessionInfo          // existing sessions, which the generated name must not collide with
	defaultDir        string
	defaultDirDisplay string
	pathInput         []byte
	cursor            int
	completionMatches []string
	lastCompletion    string
	showCompletions   bool
	error             string
	busy              bool // a remote or slow step is running in the background
}

func (w sessionWizard) screen(input []byte, maxRows int) (lines []string, cursorRow, cursorCol int) {
	cursorRow, cursorCol = -1, 0
	if maxRows <= 0 {
		return nil, cursorRow, cursorCol
	}
	fieldLabel := "Folder [" + w.defaultDirDisplay + "]: "
	lines = []string{"New session: a shell in a folder", "", fieldLabel + string(input)}
	cursorRow = len(lines) - 1
	position := min(w.cursor, len(input))
	cursorCol = ansi.StringWidth(fieldLabel + string(input[:position]))
	lines = append(lines,
		"Enter uses the default · relative paths start here",
		"Tab completes folders · Enter start · Esc cancel",
	)
	if w.showCompletions && len(w.completionMatches) > 0 {
		lines = append(lines, "Matching directories:")
		options := directoryCompletionLabels(string(input), w.completionMatches)
		for i, option := range options {
			lines = append(lines, "  "+option)
			if len(lines) >= maxRows && i < len(options)-1 {
				lines[len(lines)-1] = fmt.Sprintf("  … %d more", len(options)-i-1)
				break
			}
		}
	}
	if w.error != "" {
		lines = append(lines, "Error: "+w.error)
	}
	if cursorRow >= maxRows {
		cursorRow = -1
	}
	return capWizardLines(lines, maxRows), cursorRow, cursorCol
}

// shellName is the name a new shell session gets.
func (w sessionWizard) shellName() string {
	return launcherSessionName("terminal", w.sessions)
}

func capWizardLines(lines []string, maxRows int) []string {
	if len(lines) > maxRows {
		return lines[:maxRows]
	}
	return lines
}

// maxFieldBytes bounds a one-line field (directory, name, filter). Each insert
// copies the field, so a huge paste would otherwise freeze the interface.
const maxFieldBytes = 4096

func insertWizardText(input []byte, cursor int, value string) ([]byte, int) {
	cursor = max(0, min(cursor, len(input)))
	if len(input)+len(value) > maxFieldBytes {
		return input, cursor
	}
	updated := make([]byte, 0, len(input)+len(value))
	updated = append(updated, input[:cursor]...)
	updated = append(updated, value...)
	updated = append(updated, input[cursor:]...)
	return updated, cursor + len(value)
}

func backspaceWizardText(input []byte, cursor int) ([]byte, int) {
	cursor = max(0, min(cursor, len(input)))
	if cursor == 0 {
		return input, cursor
	}
	prefix := popUTF8(input[:cursor])
	updated := append(prefix, input[cursor:]...)
	return updated, len(prefix)
}

func deleteWizardText(input []byte, cursor int) ([]byte, int) {
	cursor = max(0, min(cursor, len(input)))
	if cursor >= len(input) {
		return input, cursor
	}
	return append(input[:cursor], input[nextUTF8(input, cursor):]...), cursor
}

func deleteWizardWord(input []byte, cursor int) ([]byte, int) {
	cursor = max(0, min(cursor, len(input)))
	end := cursor
	for cursor > 0 && input[cursor-1] == ' ' {
		cursor = len(popUTF8(input[:cursor]))
	}
	for cursor > 0 && input[cursor-1] != ' ' {
		cursor = len(popUTF8(input[:cursor]))
	}
	updated := append(input[:cursor], input[end:]...)
	return updated, cursor
}

func commonCompletion(input string, matches []string) string {
	common := commonDirectoryPrefix(matches)
	if strings.HasPrefix(common, input) && len(common) > len(input) {
		return common
	}
	return input
}

// editLine applies a line-editing key to buf; changed says whether the text
// itself changed, not just the cursor. Other keys leave both alone.
func editLine(buf []byte, cursor int, key string) (out []byte, at int, changed bool) {
	cursor = max(0, min(cursor, len(buf)))
	switch key {
	case "left":
		return buf, len(popUTF8(buf[:cursor])), false
	case "right":
		return buf, nextUTF8(buf, cursor), false
	case "home":
		return buf, 0, false
	case "end":
		return buf, len(buf), false
	case "backspace":
		buf, cursor = backspaceWizardText(buf, cursor)
	case "delete":
		buf, cursor = deleteWizardText(buf, cursor)
	case "delete-word":
		buf, cursor = deleteWizardWord(buf, cursor)
	case "clear-line":
		buf, cursor = nil, 0
	default:
		if key == "" || key[0] < 0x20 {
			return buf, cursor, false
		}
		buf, cursor = insertWizardText(buf, cursor, key)
	}
	return buf, cursor, true
}
