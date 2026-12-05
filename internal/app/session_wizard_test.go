package app

import (
	"testing"
)

func TestWizardTextEditingPreservesUTF8AndCursor(t *testing.T) {
	input := []byte("a界")
	input, cursor := insertWizardText(input, 1, "x")
	if got := string(input); got != "ax界" || cursor != 2 {
		t.Fatalf("insertWizardText = %q at %d, want ax界 at 2", got, cursor)
	}
	input, cursor = backspaceWizardText(input, cursor)
	if got := string(input); got != "a界" || cursor != 1 {
		t.Fatalf("backspaceWizardText = %q at %d, want a界 at 1", got, cursor)
	}
	input, cursor = deleteWizardText(input, cursor)
	if got := string(input); got != "a" || cursor != 1 {
		t.Fatalf("deleteWizardText = %q at %d, want a at 1", got, cursor)
	}
}

func TestInsertWizardTextIsBounded(t *testing.T) {
	input, cursor := []byte(nil), 0
	for i := 0; i < 1_000_000; i++ {
		input, cursor = insertWizardText(input, cursor, "x")
	}
	if len(input) > maxFieldBytes || cursor != len(input) {
		t.Fatalf("field grew to %d bytes, cursor %d", len(input), cursor)
	}
}
