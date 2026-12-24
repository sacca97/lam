package app

import (
	"embed"
	"fmt"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

// An agent's state is read from its pane as herdr reads it: the live screen,
// the terminal title and the last OSC 9 progress report are matched against
// the agent's detection rules, and the matching rule with the highest
// priority decides. The rules are herdr's (detect_rules/NOTICE); this file
// is its engine (src/detect/manifest.rs) in Go.

//go:embed detect_rules/*.toml
var detectRuleFiles embed.FS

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

	regex, lineRegex []detectRegexp
}

// detectRegexp is a pattern with the words its every match has. Looking for
// them is far cheaper than running the pattern, and most are not on screen.
type detectRegexp struct {
	*regexp.Regexp
	words []neededWord
}

type neededWord struct {
	text string
	fold bool // the word is in lowercase, and any case matches
}

// possible is whether the pattern can match anything in r.
func (re *detectRegexp) possible(r *cachedRegion) bool {
	for _, w := range re.words {
		in := r.text
		if w.fold {
			in = r.lowered()
		}
		if !strings.Contains(in, w.text) {
			return false
		}
	}
	return true
}

// neededWords adds to words the texts that every match of a pattern has.
func neededWords(words []neededWord, re *syntax.Regexp) []neededWord {
	switch re.Op {
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase == 0 {
			return append(words, neededWord{string(re.Rune), false})
		}
		// Not k and s, which have more forms than two: lowering the text does
		// not bring them all together. Nor what is not ASCII.
		for _, w := range strings.FieldsFunc(string(re.Rune), func(r rune) bool {
			return r >= utf8.RuneSelf || unicode.ToLower(r) == 'k' || unicode.ToLower(r) == 's'
		}) {
			words = append(words, neededWord{strings.ToLower(w), true})
		}
		return words
	case syntax.OpConcat, syntax.OpCapture, syntax.OpPlus:
	case syntax.OpRepeat:
		if re.Min == 0 {
			return words
		}
	default:
		return words
	}
	for _, sub := range re.Sub {
		words = neededWords(words, sub)
	}
	return words
}

type detectRule struct {
	detectGate
	ID             string     `toml:"id"`
	State          agentState `toml:"state"` // unknown: the screen is not the live prompt
	Priority       int        `toml:"priority"`
	Region         string     `toml:"region"`
	VisibleIdle    bool       `toml:"visible_idle"`
	VisibleBlocker bool       `toml:"visible_blocker"`
	VisibleWorking bool       `toml:"visible_working"`
	SkipUpdate     bool       `toml:"skip_state_update"`
}

// agentDetection is what one look at a pane says.
type agentDetection struct {
	State   agentState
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
	detectRules map[agentKind][]detectRule
	detectErr   error
)

// loadDetectRules compiles the bundled rules once.
func loadDetectRules() (map[agentKind][]detectRule, error) {
	detectOnce.Do(func() {
		detectRules = make(map[agentKind][]detectRule)
		for k, a := range agents {
			if a.rules == "" {
				continue
			}
			if detectRules[agentKind(k)], detectErr = loadRuleFile(a.rules); detectErr != nil {
				return
			}
		}
	})
	return detectRules, detectErr
}

func loadRuleFile(file string) ([]detectRule, error) {
	data, err := detectRuleFiles.ReadFile("detect_rules/" + file)
	if err != nil {
		return nil, err
	}
	var m detectManifest
	if _, err := toml.Decode(string(data), &m); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	for i := range m.Rules {
		r := &m.Rules[i]
		if r.Region == "" {
			r.Region = "whole_recent"
		}
		if err := r.compile(); err != nil {
			return nil, fmt.Errorf("%s rule %s: %w", file, r.ID, err)
		}
	}
	return m.Rules, nil
}

// rustEscape turns \uXXXX, which Rust's regex accepts and Go's does not,
// into \x{XXXX}.
var rustEscape = regexp.MustCompile(`\\u([0-9A-Fa-f]{4})`)

func (g *detectGate) compile() error {
	for i := range g.Contains {
		g.Contains[i] = strings.ToLower(g.Contains[i])
	}
	compile := func(patterns []string) ([]detectRegexp, error) {
		var out []detectRegexp
		for _, p := range patterns {
			p = rustEscape.ReplaceAllString(p, `\x{$1}`)
			re, err := regexp.Compile(p)
			if err != nil {
				return nil, err
			}
			tree, err := syntax.Parse(p, syntax.Perl)
			if err != nil {
				return nil, err
			}
			out = append(out, detectRegexp{re, neededWords(nil, tree)})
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

// cachedRegion is a region's text, with its lowercase and its lines worked
// out on first use: many rules only look at the title or a needle.
type cachedRegion struct {
	text     string
	lower    string
	lines    []string
	hasLower bool
	hasLines bool
}

func (r *cachedRegion) lowered() string {
	if !r.hasLower {
		r.lower, r.hasLower = strings.ToLower(r.text), true
	}
	return r.lower
}

// matches is herdr's compiled_gate_matches: every needle, every regex, a line
// for every line regex, every gate of all, one of any, none of not.
func (g *detectGate) matches(r *cachedRegion) bool {
	if !g.matchesText(r) {
		return false
	}
	for i := range g.All {
		if !g.All[i].matches(r) {
			return false
		}
	}
	if len(g.Any) > 0 && !anyGateMatches(g.Any, r) {
		return false
	}
	return !anyGateMatches(g.Not, r)
}

// matchesText is whether the region has every needle, matches every regex
// and has a line for every line regex.
func (g *detectGate) matchesText(r *cachedRegion) bool {
	for _, needle := range g.Contains {
		if !strings.Contains(r.lowered(), needle) {
			return false
		}
	}
	for i := range g.regex {
		if re := &g.regex[i]; !re.possible(r) || !re.MatchString(r.text) {
			return false
		}
	}
	for i := range g.lineRegex {
		if !g.lineRegex[i].possible(r) {
			return false
		}
	}
	if len(g.lineRegex) > 0 && !r.hasLines {
		r.lines = detectLines(r.text)
		r.hasLines = true
	}
	for _, re := range g.lineRegex {
		if !slices.ContainsFunc(r.lines, re.MatchString) {
			return false
		}
	}
	return true
}

func anyGateMatches(gates []detectGate, r *cachedRegion) bool {
	for i := range gates {
		if gates[i].matches(r) {
			return true
		}
	}
	return false
}

// detectAgentState reads an agent's state from its pane. A known agent no
// rule matches is idle, as in herdr; an agent with no rules is unknown.
func detectAgentState(agent agentKind, in detectInput) agentDetection {
	all, err := loadDetectRules()
	rules, ok := all[agent]
	if err != nil || !ok {
		return agentDetection{}
	}
	// The screen is split into lines once, and only for a region that needs
	// them: the title, the progress and the whole screen do not.
	var screenLines []string
	var screenOffsets []int
	split := false
	regions := make(map[string]*cachedRegion, 4)
	var best *detectRule
	for i := range rules {
		r := &rules[i]
		if best != nil && best.Priority >= r.Priority {
			continue // herdr keeps the first of equal priorities
		}
		reg, ok := regions[r.Region]
		if !ok {
			whole := regionIsWhole(r.Region)
			if !split && !whole {
				screenLines, screenOffsets = detectLineOffsets(in.Screen)
				split = true
			}
			reg = &cachedRegion{text: detectRegionWithLines(in, r.Region, screenLines, screenOffsets)}
			if split && strings.TrimSpace(r.Region) == "whole_recent" {
				reg.lines, reg.hasLines = screenLines, true
			}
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
	switch d.State {
	case agentUnknown:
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
	lines, _ := detectLineOffsets(text)
	return lines
}

// detectLineOffsets splits text into lines and records each
// line's starting byte offset in text.
func detectLineOffsets(text string) (lines []string, offsets []int) {
	if text == "" {
		return nil, nil
	}
	s := strings.TrimSuffix(text, "\n")
	n := strings.Count(s, "\n") + 1
	lines = make([]string, 0, n)
	offsets = make([]int, 0, n)
	off := 0
	for {
		offsets = append(offsets, off)
		idx := strings.IndexByte(s[off:], '\n')
		if idx < 0 {
			lines = append(lines, strings.TrimSuffix(s[off:], "\r"))
			return lines, offsets
		}
		lines = append(lines, strings.TrimSuffix(s[off:off+idx], "\r"))
		off += idx + 1
	}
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

// regionIsWhole reports whether the region spec names a text that needs no
// splitting of the screen into lines.
func regionIsWhole(spec string) bool {
	switch strings.TrimSpace(spec) {
	case "osc_title", "osc_progress", "whole_recent":
		return true
	}
	return false
}

func detectRegionWithLines(in detectInput, spec string, lines []string, offsets []int) string {
	text := in.Screen
	switch spec = strings.TrimSpace(spec); spec {
	case "osc_title":
		return in.Title
	case "osc_progress":
		return in.Progress
	case "whole_recent":
		return text
	case "after_last_prompt_marker":
		return afterLastLine(text, lines, offsets, codexPromptLine)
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
		return promptBlockRegion(text, spec, lines, offsets)
	case "prompt_box_body":
		return promptBoxBody(text, lines, offsets)
	case "above_prompt_box":
		return abovePromptBox(text, lines, offsets)
	case "last_non_empty_above_prompt_box":
		return lastNonEmptyLine(detectLines(abovePromptBox(text, lines, offsets)))
	case "after_last_horizontal_rule":
		return afterLastLine(text, lines, offsets, isHorizontalRule)
	}
	return countedRegion(text, spec, lines, offsets)
}

// afterLastLine is text after the last line that is, or all of it.
func afterLastLine(text string, lines []string, offsets []int, is func(string) bool) string {
	for i, line := range slices.Backward(lines) {
		if is(line) {
			return fromLineOffset(text, offsets, i+1)
		}
	}
	return text
}

// promptBlockRegion is the block marker line above the current prompt, or
// for after_current_prompt_block_marker the text from it.
func promptBlockRegion(text, spec string, lines []string, offsets []int) string {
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
}

// promptBoxBody is the text between the prompt box's top rule and the next.
func promptBoxBody(text string, lines []string, offsets []int) string {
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
}

// abovePromptBox is the text above the prompt box, or all of it.
func abovePromptBox(text string, lines []string, offsets []int) string {
	if top := promptBoxTop(lines); top >= 0 {
		return untilLineOffset(text, offsets, top)
	}
	return text
}

func lastNonEmptyLine(lines []string) string {
	for _, line := range slices.Backward(lines) {
		if strings.TrimSpace(line) != "" {
			return line
		}
	}
	return ""
}

// countedRegion is a region that takes a count: bottom_lines(n),
// bottom_non_empty_lines(n) and top_non_empty_lines(n).
func countedRegion(text, spec string, lines []string, offsets []int) string {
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
	for i, line := range slices.Backward(lines) {
		if codexPromptLine(line) {
			p = i
			break
		}
	}
	if p < 0 {
		return -1
	}
	if slices.ContainsFunc(lines[p+1:], codexBlockMarker) {
		return -1
	}
	return p
}

// promptBoxTop is the second horizontal rule from the bottom: the top of a
// prompt box drawn between two rules.
func promptBoxTop(lines []string) int {
	seen := 0
	for i, line := range slices.Backward(lines) {
		if isHorizontalRule(line) {
			seen++
			if seen == 2 {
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
func detectAgents() []agentKind {
	var out []agentKind
	for k, a := range agents {
		if a.rules != "" {
			out = append(out, agentKind(k))
		}
	}
	return out
}
