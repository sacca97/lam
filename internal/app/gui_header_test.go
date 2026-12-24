//go:build gui

package app

import "testing"

func TestHeaderNamesOnlyWhatRuns(t *testing.T) {
	for want, s := range map[string]sessionInfo{
		"claude":   {Name: "claude-api", Label: "api-claude-2", CWD: "/src/api", Command: "claude"},
		"agy":      {Name: "my name", Named: true, Command: "agy"},
		"terminal": {Name: "shell-1", Label: "api", CWD: "/src/api", Command: "zsh"},
	} {
		if got := headerName(s); got != want {
			t.Errorf("header of %+v is %q, want %q", s, got, want)
		}
	}
}
