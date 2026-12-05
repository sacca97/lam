package app

import (
	"strings"
)

// sessionWizard is the new-session form: the folder a shell starts in. An
// agent is run in that shell like anywhere else. busy is set while the
// folder is resolved or the session is created in the background.
type sessionWizard struct {
	host              string                 // the remote machine the session is for; empty for this one
	src               sessionDirectorySource // where its folders are browsed; nil means the default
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
