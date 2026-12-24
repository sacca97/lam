package app

import (
	"math/rand"
	"regexp/syntax"
	"strings"
	"testing"
	"unicode"
)

func TestDetectRulesCompile(t *testing.T) {
	rules, err := loadDetectRules()
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range detectAgents() {
		if len(rules[agent]) == 0 {
			t.Errorf("%s has no rules", agent)
		}
	}
}

func TestDetectAgentState(t *testing.T) {
	const rule = "────────────────────────────────────────"
	for _, c := range []struct {
		name, agent string
		in          detectInput
		want        agentState
		visible     bool
	}{
		{"claude at its prompt", "claude", detectInput{Screen: "⏺ Done.\n\n" + rule + "\n❯ \n" + rule + "\n  ? for shortcuts\n"}, agentIdle, true},
		{"claude working", "claude", detectInput{Screen: "✻ Pondering… (12s · ↓ 300 tokens)\n\n" + rule + "\n❯ \n" + rule + "\n  ⏵⏵ accept edits on · esc to interrupt\n"}, agentWorking, true},
		{"claude working by title", "claude", detectInput{Screen: "anything", Title: "⠂ Fix the bug"}, agentWorking, true},
		{"claude asking", "claude", detectInput{Screen: " Bash command\n   rm -rf build\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel · Tab to amend · ctrl+e to explain\n"}, agentBlocked, true},
		{"claude transcript", "claude", detectInput{Screen: "lots of history\n  Showing detailed transcript · ctrl+o to toggle\n"}, agentUnknown, false},
		{"codex working", "codex", detectInput{Screen: "• Working (5s • esc to interrupt)\n\n› \n"}, agentWorking, true},
		{"codex idle title", "codex", detectInput{Screen: "› ", Title: "repo"}, agentIdle, true},
		{"codex approval", "codex", detectInput{Screen: "› fix it\n\nAllow command?\n  ls -la\n"}, agentBlocked, true},
		{"pi working", "pi", detectInput{Screen: "output\n⠋ Working\n"}, agentWorking, true},
		{"pi idle by default", "pi", detectInput{Screen: "> \n"}, agentIdle, false},
		{"opencode asking", "opencode", detectInput{Screen: "△ Permission required\n  bash ls\n"}, agentBlocked, true},
		{"agy working", "agy", detectInput{Screen: "⠙ Reading files\n" + rule + "\n> \n" + rule + " esc to cancel\n"}, agentWorking, true},
		{"no rules", "omp", detectInput{Screen: "anything"}, agentUnknown, false},
	} {
		got := detectAgentState(agentByName(c.agent), c.in)
		if got.State != c.want || got.Visible != c.visible {
			t.Errorf("%s: %+v, want %q visible %v", c.name, got, c.want, c.visible)
		}
	}
}

func TestDetectRegions(t *testing.T) {
	in := detectInput{Screen: "a\n\nb\n───\nbox\n───\nfoot\n"}
	for spec, want := range map[string]string{
		"bottom_non_empty_lines(2)":  "───\nfoot\n",
		"top_non_empty_lines(2)":     "a\n\nb\n",
		"after_last_horizontal_rule": "foot\n",
		"prompt_box_body":            "box\n",
		"above_prompt_box":           "a\n\nb\n",
	} {
		if got := detectRegion(in, spec); got != want {
			t.Errorf("%s = %q, want %q", spec, got, want)
		}
	}
}

func BenchmarkDetectAgentState(b *testing.B) {
	rule := strings.Repeat("─", 200)
	bodyLine := "│ func handleRequest(ctx context.Context, req *Request) (*Response, error) { return process(ctx, req) } // realistic 200-col terminal line padding here │\n"
	body := strings.Repeat(bodyLine, 54)

	cases := []struct {
		name string
		in   detectInput
		want agentState
	}{
		{
			name: "Idle",
			in:   detectInput{Screen: body + "⏺ Done.\n\n" + rule + "\n❯ \n" + rule + "\n  ? for shortcuts\n"},
			want: agentIdle,
		},
		{
			name: "Working",
			in:   detectInput{Screen: body + "✻ Pondering… (12s · ↓ 300 tokens)\n\n" + rule + "\n❯ \n" + rule + "\n  ⏵⏵ accept edits on · esc to interrupt\n"},
			want: agentWorking,
		},
		{
			name: "Waiting",
			in:   detectInput{Screen: body + " Bash command\n   rm -rf build\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel · Tab to amend · ctrl+e to explain\n"},
			want: agentBlocked,
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			if got := detectAgentState(claudeAgent, tc.in); got.State != tc.want {
				b.Fatalf("setup mismatch: got %q, want %q", got.State, tc.want)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_ = detectAgentState(claudeAgent, tc.in)
			}
		})
	}
}

// Looking for a pattern's word first never hides a match of the pattern.
func TestNeededWordsAreInEveryMatch(t *testing.T) {
	for _, c := range []struct{ pattern, words string }{
		{`(?m)^a.*esc to interrupt(?:x|$)`, "a|esc to interrupt"},
		{`(?:one|two)\s+x`, "x"},
		{`(three)?four`, "four"},
		{`(three)+4`, "three|4"},
		{`(three){0,2}`, ""},
		{`(?i)tasks open`, "ta| open"},
		{`(?i)Yes\b`, "ye"},
		{`\S`, ""},
	} {
		tree, err := syntax.Parse(c.pattern, syntax.Perl)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, w := range neededWords(nil, tree) {
			got = append(got, w.text)
		}
		if g := strings.Join(got, "|"); g != c.words {
			t.Errorf("%s needs %q, want %q", c.pattern, g, c.words)
		}
	}
	// Texts the patterns are made to match, from the patterns themselves.
	all, err := loadDetectRules()
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(1))
	matched := 0
	var check func(g *detectGate)
	check = func(g *detectGate) {
		for _, res := range [][]detectRegexp{g.regex, g.lineRegex} {
			for i := range res {
				tree, err := syntax.Parse(res[i].String(), syntax.Perl)
				if err != nil {
					t.Fatal(err)
				}
				for range 300 {
					var b strings.Builder
					example(&b, tree, r)
					reg := &cachedRegion{text: b.String()}
					if !res[i].MatchString(reg.text) {
						continue
					}
					matched++
					if !res[i].possible(reg) {
						t.Fatalf("%s matches %q, without one of %v", res[i], reg.text, res[i].words)
					}
				}
			}
		}
		for _, nested := range [][]detectGate{g.All, g.Any, g.Not} {
			for i := range nested {
				check(&nested[i])
			}
		}
	}
	for _, rules := range all {
		for i := range rules {
			check(&rules[i].detectGate)
		}
	}
	if matched < 5000 {
		t.Errorf("only %d examples matched", matched)
	}
}

// example writes a text that re is likely to match.
func example(b *strings.Builder, re *syntax.Regexp, r *rand.Rand) {
	times := func(from, to int) {
		if to < 0 {
			to = from + 3
		}
		for range from + r.Intn(to-from+1) {
			example(b, re.Sub[0], r)
		}
	}
	switch re.Op {
	case syntax.OpLiteral:
		for _, c := range re.Rune {
			if re.Flags&syntax.FoldCase != 0 && r.Intn(2) == 0 {
				c = unicode.SimpleFold(c)
			}
			b.WriteRune(c)
		}
	case syntax.OpCharClass:
		i := 2 * r.Intn(len(re.Rune)/2)
		b.WriteRune(re.Rune[i] + rune(r.Intn(min(int(re.Rune[i+1]-re.Rune[i])+1, 60))))
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		b.WriteByte('q')
	case syntax.OpStar:
		times(0, -1)
	case syntax.OpPlus:
		times(1, -1)
	case syntax.OpQuest:
		times(0, 1)
	case syntax.OpRepeat:
		times(re.Min, re.Max)
	case syntax.OpAlternate:
		example(b, re.Sub[r.Intn(len(re.Sub))], r)
	case syntax.OpConcat, syntax.OpCapture:
		for _, sub := range re.Sub {
			example(b, sub, r)
		}
	default: // places, not text
	}
}
