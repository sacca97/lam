package app

import (
	"strings"
)

// maxFieldBytes bounds a one-line field (directory, name, filter). Each insert
// copies the field, so a huge paste would otherwise freeze the interface.
const maxFieldBytes = 4096

func insertWizardText(input []byte, cursor int, value string) (text []byte, caret int) {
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

func backspaceWizardText(input []byte, cursor int) (text []byte, caret int) {
	cursor = max(0, min(cursor, len(input)))
	if cursor == 0 {
		return input, cursor
	}
	prefix := popUTF8(input[:cursor])
	return append(prefix, input[cursor:]...), len(prefix)
}

func deleteWizardText(input []byte, cursor int) (text []byte, caret int) {
	cursor = max(0, min(cursor, len(input)))
	if cursor >= len(input) {
		return input, cursor
	}
	return append(input[:cursor], input[nextUTF8(input, cursor):]...), cursor
}

func deleteWizardWord(input []byte, cursor int) (text []byte, caret int) {
	cursor = max(0, min(cursor, len(input)))
	end := cursor
	for cursor > 0 && input[cursor-1] == ' ' {
		cursor = len(popUTF8(input[:cursor]))
	}
	for cursor > 0 && input[cursor-1] != ' ' {
		cursor = len(popUTF8(input[:cursor]))
	}
	return append(input[:cursor], input[end:]...), cursor
}

func commonCompletion(input string, matches []string) string {
	common := commonDirectoryPrefix(matches)
	if strings.HasPrefix(common, input) && len(common) > len(input) {
		return common
	}
	return input
}
