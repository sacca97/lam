package app

import (
	"embed"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"
)

// An agent's state is read from its pane as herdr reads it: the live screen,
// the terminal title and the last OSC 9 progress report are matched against
// the agent's detection rules, and the matching rule with the highest
// priority decides. The rules are herdr's (detect_rules/NOTICE); this file
// is its engine (src/detect/manifest.rs) in Go.

// The states an agent can be in. Unknown means the screen is not the live
// prompt (a transcript viewer, a menu): the state stays as it was.
const (
	agentUnknown = ""
	agentIdle    = "idle"
	agentWorking = "working"
	agentBlocked = "blocked" // waiting for an answer: an approval, a question
)

//go:embed detect_rules/*.toml
var detectRuleFiles embed.FS

// detectRuleFile names the rules for each agent lam knows. omp has no rules
// of its own (herdr reads its state only from its integration).
var detectRuleFile = map[string]string{
	"claude":   "claude.toml",
	"codex":    "codex.toml",
	"opencode": "opencode.toml",
	"pi":       "pi.toml",
	"agy":      "antigravity.toml",
}

type detectManifest struct {
	ID    string       `toml:"id"`
	Rules []detectRule `toml:"rules"`
}

type detectGate struct {
	All       []detectGate `toml:"all"`
	Any       []detectGate `toml:"any"`
	Not       []detectGate `toml:"not"`
	Contains  []string     `toml:"contains"`
	Regex     []string     `toml:"regex"`
	LineRegex []string     `toml:"line_regex"`

	regex, lineRegex []*regexp.Regexp
}

type detectRule struct {
	detectGate
	ID             string `toml:"id"`
	State          string `toml:"state"`
	Priority       int    `toml:"priority"`
	Region         string `toml:"region"`
	VisibleIdle    bool   `toml:"visible_idle"`
	VisibleBlocker bool   `toml:"visible_blocker"`
	VisibleWorking bool   `toml:"visible_working"`
	SkipUpdate     bool   `toml:"skip_state_update"`
}

// agentDetection is what one look at a pane says.
type agentDetection struct {
	State   string
	Rule    string // the rule that decided; empty for the fallback
	Visible bool   // the screen itself shows the state's own chrome, not just a hint
	Skip    bool   // the screen is not the live prompt: keep the last state
}

// detectInput is what is read from a pane.
type detectInput struct {
	Screen   string // the live screen as plain text
	Title    string // the terminal title, as the program set it
	Progress string // the last OSC 9 progress report, as "4;state[;percent]"
}

var (
	detectOnce  sync.Once
	detectRules map[string][]detectRule
	detectErr   error
)

// loadDetectRules compiles the bundled rules once.
func loadDetectRules() (map[string][]detectRule, error) {
	detectOnce.Do(func() {
		detectRules = map[string][]detectRule{}
		for agent, file := range detectRuleFile {
			data, err := detectRuleFiles.ReadFile("detect_rules/" + file)
			if err != nil {
				detectErr = err
				return
			}
			var m detectManifest
			if _, err := toml.Decode(string(data), &m); err != nil {
				detectErr = fmt.Errorf("%s: %w", file, err)
				return
			}
			for i := range m.Rules {
				r := &m.Rules[i]
				if r.Region == "" {
					r.Region = "whole_recent"
				}
				if err := r.detectGate.compile(); err != nil {
					detectErr = fmt.Errorf("%s rule %s: %w", file, r.ID, err)
					return
				}
			}
			detectRules[agent] = m.Rules
		}
	})
	return detectRules, detectErr
}

// rustEscape turns \uXXXX, which Rust's regex accepts and Go's does not,
// into \x{XXXX}.
var rustEscape = regexp.MustCompile(`\\u([0-9A-Fa-f]{4})`)

func (g *detectGate) compile() error {
	for i := range g.Contains {
		g.Contains[i] = strings.ToLower(g.Contains[i])
	}
	compile := func(patterns []string) ([]*regexp.Regexp, error) {
		var out []*regexp.Regexp
		for _, p := range patterns {
			re, err := regexp.Compile(rustEscape.ReplaceAllString(p, `\x{$1}`))
			if err != nil {
				return nil, err
			}
			out = append(out, re)
		}
		return out, nil
	}
	var err error
	if g.regex, err = compile(g.Regex); err != nil {
		return err
	}
	if g.lineRegex, err = compile(g.LineRegex); err != nil {
		return err
	}
	for _, nested := range [][]detectGate{g.All, g.Any, g.Not} {
		for i := range nested {
			if err := nested[i].compile(); err != nil {
				return err
			}
		}
	}
	return nil
}

type cachedRegion struct {
	text     string
	lower    string
	lines    []string
	hasLines bool
}

// matches is herdr's compiled_gate_matches: every needle, every regex, a line
// for every line regex, every gate of all, one of any, none of not.
func (g *detectGate) matches(r *cachedRegion) bool {
	for _, needle := range g.Contains {
		if !strings.Contains(r.lower, needle) {
			return false
		}
	}
	for _, re := range g.regex {
		if !re.MatchString(r.text) {
			return false
		}
	}
	if len(g.lineRegex) > 0 {
		if !r.hasLines {
			r.lines = detectLines(r.text)
			r.hasLines = true
		}
		for _, re := range g.lineRegex {
			found := false
			for _, line := range r.lines {
				if re.MatchString(line) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	for i := range g.All {
		if !g.All[i].matches(r) {
			return false
		}
	}
	if len(g.Any) > 0 {
		found := false
		for i := range g.Any {
			if g.Any[i].matches(r) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	for i := range g.Not {
		if g.Not[i].matches(r) {
			return false
		}
	}
	return true
}

// detectAgentState reads an agent's state from its pane. A known agent no
// rule matches is idle, as in herdr; an agent with no rules is unknown.
func detectAgentState(agent string, in detectInput) agentDetection {
	all, err := loadDetectRules()
	rules, ok := all[agent]
	if err != nil || !ok {
		return agentDetection{}
	}
	screenLines, screenOffsets := detectLineOffsets(in.Screen)
	regions := make(map[string]*cachedRegion)
	var best *detectRule
	for i := range rules {
		r := &rules[i]
		if best != nil && best.Priority >= r.Priority {
			continue // herdr keeps the first of equal priorities
		}
		reg, ok := regions[r.Region]
		if !ok {
			text := detectRegionWithLines(in, r.Region, screenLines, screenOffsets)
			reg = &cachedRegion{text: text, lower: strings.ToLower(text)}
			regions[r.Region] = reg
		}
		if r.matches(reg) {
			best = r
		}
	}
	if best == nil {
		return agentDetection{State: agentIdle}
	}
	d := agentDetection{State: best.State, Rule: best.ID, Skip: best.SkipUpdate}
	if d.State == "unknown" {
		d.State = agentUnknown
	}
	switch d.State {
	case agentIdle:
		d.Visible = best.VisibleIdle
	case agentBlocked:
		d.Visible = best.VisibleBlocker
	case agentWorking:
		d.Visible = best.VisibleWorking
	}
	return d
}

// detectLines splits text into lines as Rust's str::lines does: no empty
// last line for a trailing newline, and a \r before the newline dropped.
func detectLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

// detectLineOffsets splits text into lines like detectLines and records each
// line's starting byte offset in text.
func detectLineOffsets(text string) ([]string, []int) {
	if text == "" {
		return nil, nil
	}
	s := strings.TrimSuffix(text, "\n")
	n := strings.Count(s, "\n") + 1
	lines := make([]string, 0, n)
	offsets := make([]int, 0, n)
	off := 0
	for {
		offsets = append(offsets, off)
		if idx := strings.IndexByte(s[off:], '\n'); idx >= 0 {
			lines = append(lines, strings.TrimSuffix(s[off:off+idx], "\r"))
			off += idx + 1
		} else {
			lines = append(lines, strings.TrimSuffix(s[off:], "\r"))
			break
		}
	}
	return lines, offsets
}

// fromLineOffset is text from the start of line i.
func fromLineOffset(text string, offsets []int, i int) string {
	if i <= 0 {
		return text
	}
	if i >= len(offsets) {
		return ""
	}
	return text[offsets[i]:]
}

// untilLineOffset is text up to the start of line i.
func untilLineOffset(text string, offsets []int, i int) string {
	if i <= 0 {
		return ""
	}
	if i >= len(offsets) {
		return text
	}
	return text[:offsets[i]]
}

// detectRegion is the part of the input a rule looks at.
func detectRegion(in detectInput, spec string) string {
	lines, offsets := detectLineOffsets(in.Screen)
	return detectRegionWithLines(in, spec, lines, offsets)
}

func detectRegionWithLines(in detectInput, spec string, lines []string, offsets []int) string {
	spec = strings.TrimSpace(spec)
	switch spec {
	case "osc_title":
		return in.Title
	case "osc_progress":
		return in.Progress
	}
	text := in.Screen
	switch spec {
	case "whole_recent":
		return text
	case "after_last_prompt_marker":
		for i := len(lines) - 1; i >= 0; i-- {
			if codexPromptLine(lines[i]) {
				return fromLineOffset(text, offsets, i+1)
			}
		}
		return text
	case "before_current_prompt_marker":
		if i := currentCodexPrompt(lines); i >= 0 {
			return untilLineOffset(text, offsets, i)
		}
		return text
	case "whole_recent_without_current_prompt_marker":
		if currentCodexPrompt(lines) >= 0 {
			return ""
		}
		return text
	case "current_prompt_block_marker", "after_current_prompt_block_marker":
		p := currentCodexPrompt(lines)
		for i := p - 1; p >= 0 && i >= 0; i-- {
			if codexBlockMarker(lines[i]) {
				if spec == "current_prompt_block_marker" {
					return lines[i]
				}
				return fromLineOffset(text, offsets, i)
			}
		}
		return ""
	case "prompt_box_body":
		top := promptBoxTop(lines)
		if top < 0 {
			return ""
		}
		end := len(lines)
		for i := top + 1; i < len(lines); i++ {
			if isHorizontalRule(lines[i]) {
				end = i
				break
			}
		}
		return strings.TrimPrefix(untilLineOffset(text, offsets, end), untilLineOffset(text, offsets, top+1))
	case "above_prompt_box", "last_non_empty_above_prompt_box":
		above := text
		if top := promptBoxTop(lines); top >= 0 {
			above = untilLineOffset(text, offsets, top)
		}
		if spec == "above_prompt_box" {
			return above
		}
		above_lines := detectLines(above)
		for i := len(above_lines) - 1; i >= 0; i-- {
			if strings.TrimSpace(above_lines[i]) != "" {
				return above_lines[i]
			}
		}
		return ""
	case "after_last_horizontal_rule":
		for i := len(lines) - 1; i >= 0; i-- {
			if isHorizontalRule(lines[i]) {
				return fromLineOffset(text, offsets, i+1)
			}
		}
		return text
	}
	if n, ok := regionCount(spec, "bottom_lines"); ok {
		return fromLineOffset(text, offsets, max(0, len(lines)-n))
	}
	if n, ok := regionCount(spec, "bottom_non_empty_lines"); ok {
		start, seen := -1, 0
		for i := len(lines) - 1; i >= 0 && seen < n; i-- {
			if strings.TrimSpace(lines[i]) != "" {
				start, seen = i, seen+1
			}
		}
		if start < 0 {
			return ""
		}
		return fromLineOffset(text, offsets, start)
	}
	if n, ok := regionCount(spec, "top_non_empty_lines"); ok && n > 0 {
		end, seen := -1, 0
		for i := 0; i < len(lines) && seen < n; i++ {
			if strings.TrimSpace(lines[i]) != "" {
				end, seen = i, seen+1
			}
		}
		if end < 0 {
			return ""
		}
		return untilLineOffset(text, offsets, end+1)
	}
	return ""
}

func regionCount(spec, name string) (int, bool) {
	rest, ok := strings.CutPrefix(spec, name+"(")
	if !ok || !strings.HasSuffix(rest, ")") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSuffix(rest, ")"))
	return n, err == nil
}

func codexPromptLine(line string) bool { return line == "›" || strings.HasPrefix(line, "› ") }

func codexBlockMarker(line string) bool {
	for _, p := range []string{"•", "■", "✗", "✓"} {
		if strings.HasPrefix(line, p) {
			return true
		}
	}
	return false
}

// currentCodexPrompt is the last prompt line with no response block after
// it, or -1.
func currentCodexPrompt(lines []string) int {
	p := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if codexPromptLine(lines[i]) {
			p = i
			break
		}
	}
	if p < 0 {
		return -1
	}
	for _, l := range lines[p+1:] {
		if codexBlockMarker(l) {
			return -1
		}
	}
	return p
}

// promptBoxTop is the second horizontal rule from the bottom: the top of a
// prompt box drawn between two rules.
func promptBoxTop(lines []string) int {
	seen := 0
	for i := len(lines) - 1; i >= 0; i-- {
		if isHorizontalRule(lines[i]) {
			if seen++; seen == 2 {
				return i
			}
		}
	}
	return -1
}

// isHorizontalRule is a line of ─, alone or with a label after three or more.
func isHorizontalRule(line string) bool {
	t := strings.TrimSpace(line)
	n := 0
	for _, r := range t {
		if r != '─' {
			break
		}
		n++
	}
	if n == 0 {
		return false
	}
	return strings.TrimSpace(t[n*len("─"):]) == "" || n >= 3
}

// detectAgents lists the agents with rules, for tests.
func detectAgents() []string {
	var out []string
	for a := range detectRuleFile {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}
