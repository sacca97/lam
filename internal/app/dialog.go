package app

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// confirmDialog is a centered two-button prompt drawn like the help box. The
// first button is the default.
type confirmDialog struct {
	title   string
	body    []string
	buttons [2]string
	hint    string
}

func (d confirmDialog) overlay(cols, rows, selected int) string {
	if cols < 20 || rows < 8 {
		return ""
	}
	if fit := rows - 7; len(d.body) > fit { // a long body would push the buttons off screen
		d.body = append(append([]string(nil), d.body[:fit-1]...), "…")
	}
	buttonRow := func(width int) string {
		render := func(label string, on bool) string {
			label = " " + label + " "
			if on {
				return "\033[48;5;108m\033[38;5;235m" + label + "\033[48;5;235m"
			}
			return "\033[48;5;238m\033[38;5;250m" + label + "\033[48;5;235m"
		}
		first, second := render(d.buttons[0], selected == 0), render(d.buttons[1], selected == 1)
		used := ansi.StringWidth(d.buttons[0]) + ansi.StringWidth(d.buttons[1]) + 4 + 2
		pad := max(0, (width-used)/2)
		return spaces(pad) + first + "  " + second
	}

	want := ansi.StringWidth(d.title) + ansi.StringWidth(d.hint) + 4
	for _, line := range d.body {
		want = max(want, ansi.StringWidth(line)+2)
	}
	want = max(want, ansi.StringWidth(d.buttons[0])+ansi.StringWidth(d.buttons[1])+8)
	boxWidth := min(max(want+2, 36), cols-4)
	body := []string{""}
	for _, line := range d.body {
		body = append(body, " "+line)
	}
	body = append(body, "", buttonRow(boxWidth-2))
	return drawBox(cols, rows, boxWidth, d.title, d.hint, body)
}

func restoreDialogBody(entries []manifestEntry) []string {
	body := []string{fmt.Sprintf("%d previous session(s) ended without being stopped:", len(entries))}
	const shown = 6
	for i, e := range entries {
		if i == shown {
			body = append(body, fmt.Sprintf("  … and %d more", len(entries)-shown))
			break
		}
		body = append(body, "  "+e.Name)
	}
	return append(body, "Reopen them and resume their agents?")
}

// settingsOverlay draws the settings box: one row per setting, the chosen
// row's value highlighted.
func settingsOverlay(cols, rows int, s uiSettings, row int) string {
	if cols < 40 || rows < 10 {
		return ""
	}
	placement := "Below"
	if s.TerminalPlacement == terminalRight {
		placement = "Right"
	}
	notifications := "On"
	if s.MuteNotifications {
		notifications = "Off"
	}
	items := [][2]string{
		{"Terminal position", placement},
		{"Terminal size", fmt.Sprintf("%d%%", s.TerminalPercent)},
		{"Notify when done", notifications},
	}
	const title, hint = "Settings", "↑/↓ choose · ←/→ change · Esc close"
	body := make([]string, len(items))
	for i, item := range items {
		value := " ‹ " + item[1] + " › "
		if i == row {
			value = "\033[48;5;108m\033[38;5;235m" + value + "\033[48;5;235m\033[38;5;250m"
		}
		body[i] = fitCell(" "+item[0], 24) + value
	}
	return drawBox(cols, rows, min(cols-4, max(len(title)+ansi.StringWidth(hint)+8, 50)), title, hint, body)
}

// quitAllBody lists what quitting with Ctrl+Q will terminate.
func quitAllBody(sessions []sessionInfo, remote bool) []string {
	where := ""
	if remote {
		where = " on the remote host"
	}
	body := []string{fmt.Sprintf("Stop %d session(s)%s and quit?", len(sessions), where)}
	for i, s := range sessions {
		if i == 4 && len(sessions) > 5 {
			body = append(body, fmt.Sprintf("… and %d more", len(sessions)-4))
			break
		}
		body = append(body, "  "+s.Name)
	}
	return append(body, "Their running programs will be terminated.")
}

// boxBorder and boxText color the TUI's centered boxes.
const boxBorder, boxText = "\033[48;5;235m\033[38;5;108m", "\033[38;5;250m"

// drawBox draws a box boxWidth wide centered on the screen: a title row with
// a hint on the right, a rule, then the body rows. A row may switch colors;
// each is fitted to the box.
func drawBox(cols, rows, boxWidth int, title, hint string, body []string) string {
	inner := boxWidth - 2
	top := max(1, (rows-len(body)-4)/2+1)
	left := max(1, (cols-boxWidth)/2+1)
	var out strings.Builder
	rule := func(row int, l, r string) {
		fmt.Fprintf(&out, "\033[%d;%dH%s%s%s%s\033[0m", row, left, boxBorder, l, strings.Repeat("─", inner), r)
	}
	line := func(row int, content string) {
		fmt.Fprintf(&out, "\033[%d;%dH%s│%s%s%s│\033[0m", row, left, boxBorder, boxText, fitCell(content, inner), boxBorder)
	}
	title, hint = " "+title, hint+" "
	rule(top, "┌", "┐")
	line(top+1, title+spaces(max(1, inner-ansi.StringWidth(title)-ansi.StringWidth(hint)))+hint)
	rule(top+2, "├", "┤")
	for i, l := range body {
		line(top+3+i, l)
	}
	rule(top+3+len(body), "└", "┘")
	return out.String()
}
