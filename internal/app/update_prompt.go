package app

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"
)

// stdinPrompt is shared by every question so buffered input is not lost
// between two prompts.
var stdinPrompt = bufio.NewReader(os.Stdin)

// askYesNo asks on the terminal; anything but y/yes is a no.
func askYesNo(question string) bool {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return false // nobody to ask: a script or wrapper must not hang
	}
	fmt.Fprintf(os.Stderr, "%s [y/N] ", question)
	line, _ := stdinPrompt.ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}
