package app

import (
	"fmt"
	"slices"
	"strings"
)

// agentKind is a coding agent lam knows, or noAgent for any other program.
type agentKind uint8

const (
	noAgent agentKind = iota
	claudeAgent
	codexAgent
	opencodeAgent
	piAgent
	ompAgent
	agyAgent
)

// agentSpec is everything lam knows about one agent.
type agentSpec struct {
	name    string   // its program, and its name on the wire
	display string   // its name for people
	icon    string   // agent_icons/<icon>.png
	rules   string   // detect_rules/<rules>: how its screen shows its state; "" for none
	auto    string   // the flags that start it approving by itself (never "bypass everything")
	resume  string   // the words after its name that resume its last conversation in a folder
	resumed []string // besides resume's first word, these on its command line resume one already
	// resumeID are the words after its name that resume one conversation,
	// %s its ID (herdr's src/agent_resume.rs plan); "" when lam cannot.
	resumeID string
	aliases  []string // other program names it runs as
	reports  string   // the word before the conversation in the command it reports (program_resume.go)
	endsIdle bool     // it reports a finished turn as idle, not done (program_status.go)
}

const continueFlag = "--continue"

// piSession are the flags of pi and the agents like it that pick a conversation.
var piSession = []string{"-c", "--session", "-s", "--resume", "-r"}

// agents is indexed by agentKind.
var agents = [...]agentSpec{
	noAgent: {},
	claudeAgent: {
		name: "claude", display: "Claude Code", icon: "claude", rules: "claude.toml", auto: "--permission-mode auto",
		resume: continueFlag, resumed: []string{"-c", "--resume", "-r"}, resumeID: "--resume %s", reports: "--resume", aliases: []string{"claude-code"},
	},
	codexAgent: {
		name: "codex", display: "Codex", icon: "codex", rules: "codex.toml", auto: "--approve-for-me",
		resume: "resume --last", resumed: []string{"--last"}, resumeID: "resume %s", reports: "resume",
	},
	opencodeAgent: {
		name: "opencode", display: "OpenCode", icon: "opencode", rules: "opencode.toml",
		resume: continueFlag, resumed: piSession, resumeID: "--session %s", reports: "--session", endsIdle: true, aliases: []string{"opencode-native"},
	},
	piAgent: {name: "pi", display: "Pi", icon: "pi", rules: "pi.toml", resume: continueFlag, resumed: piSession, resumeID: "--session %s", reports: "--session"},
	// omp has no rules of its own (herdr reads its state only from its integration).
	ompAgent: {
		name: "omp", display: "Oh My Pi", icon: "omp",
		resume: continueFlag, resumed: piSession, resumeID: "--resume=%s", reports: "--restore", aliases: []string{"oh-my-pi"},
	},
	agyAgent: {
		name: "agy", display: "Antigravity", icon: "antigravity", rules: "antigravity.toml", auto: "--mode auto",
		resume: continueFlag, resumed: []string{"-c", "--conversation"}, resumeID: "--conversation %s", aliases: []string{"antigravity"},
	},
}

func (k agentKind) spec() agentSpec {
	if int(k) < len(agents) {
		return agents[k]
	}
	return agentSpec{}
}

func (k agentKind) String() string { return k.spec().name }

func (k agentKind) MarshalText() ([]byte, error) { return []byte(k.String()), nil }

// UnmarshalText reads an agent this lam does not know as noAgent.
func (k *agentKind) UnmarshalText(b []byte) error {
	*k = agentByName(string(b))
	return nil
}

// agentByName is the agent a program name runs, or noAgent.
func agentByName(name string) agentKind {
	if name == "" {
		return noAgent
	}
	for k, a := range agents {
		if a.name == name || slices.Contains(a.aliases, name) {
			return agentKind(k)
		}
	}
	return noAgent
}

// supportedLaunchers are the agents' program names, in the order offered.
var supportedLaunchers = func() []string {
	var out []string
	for _, a := range agents[1:] {
		out = append(out, a.name)
	}
	return out
}()

// paneAgent is the agent in a pane: the program in its foreground when that
// is known, else the command the session was started with.
func paneAgent(program, command string) agentKind {
	if program == "" {
		program = commandName(command)
	}
	return agentByName(program)
}

// launcherCmd starts an agent approving by itself.
func launcherCmd(launcher string) string {
	return strings.TrimSpace(launcher + " " + agentByName(launcher).spec().auto)
}

// resumeCommand is command continuing the agent's last conversation in its
// folder: the agent's resume words right after its name, unless the command
// resumes one already, and without the prompt it was started with, which
// would start that work over. Other commands are returned unchanged.
func resumeCommand(command string) string {
	words := shellWords(command)
	if len(words) == 0 {
		return command
	}
	a := agentByName(words[0].text).spec()
	if a.resume == "" {
		return command
	}
	resumes := slices.ContainsFunc(words[1:], func(w shellWord) bool { return a.picksConversation(w.text) })
	out := []string{words[0].raw}
	if !resumes {
		out = append(out, a.resume)
	}
	return strings.Join(append(out, keptArgs(words, nil)...), " ")
}

// resumeSessionCommand is command resuming the agent's own conversation s,
// with the flags it was started with but not those picking a conversation,
// nor its prompt. It reports false when command does not run s's agent.
func resumeSessionCommand(command string, s *agentSession) (string, bool) {
	words := shellWords(command)
	if s == nil || len(words) == 0 || agentByName(words[0].text) != s.Agent {
		return "", false
	}
	a := s.Agent.spec()
	if a.resumeID == "" || !validAgentSession(s.Agent, s.ID) {
		return "", false
	}
	out := []string{words[0].raw, fmt.Sprintf(a.resumeID, shellArg(s.ID))}
	return strings.Join(append(out, keptArgs(words, a.picksConversation)...), " "), true
}

// picksConversation reports whether a word of the agent's command line
// resumes a conversation: its resume subcommand or flag, or one of resumed.
func (a agentSpec) picksConversation(word string) bool {
	if a.resume == "" {
		return false
	}
	flag, _, _ := strings.Cut(word, "=")
	return word == strings.Fields(a.resume)[0] || slices.Contains(a.resumed, flag)
}

// keptArgs are the words after a command's name worth keeping when it is
// started again: its flags and arguments, without its prompt, nor the words
// drop picks (with the value that follows each).
func keptArgs(words []shellWord, drop func(string) bool) []string {
	var out []string
	dropped := false // the word before was dropped: a value of it goes too
	for i, w := range words[1:] {
		prev := words[i].text // the word before w
		flag := strings.HasPrefix(w.text, "-")
		switch {
		case w.text == "--":
			return out // a prompt follows
		case drop != nil && drop(w.text):
			dropped = !strings.Contains(w.text, "=")
			continue
		case dropped && !flag:
			// the dropped word's value
		case flag:
			out = append(out, w.raw)
		case strings.Contains(prev, "prompt"):
			out = out[:len(out)-1] // a prompt, with the flag that gave it
		case strings.HasPrefix(prev, "-") && !strings.Contains(prev, "="):
			out = append(out, w.raw) // an option's value
		case w.quoted:
			// a prompt
		default:
			out = append(out, w.raw) // a subcommand or an argument
		}
		dropped = false
	}
	return out
}

// shellArg is s as one word of a shell command line, quoted only if needed.
func shellArg(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !plainIDRune(r) && r != '/' }) < 0 {
		return s
	}
	return shellQuote(s)
}

// shellWord is one word of a command line: as typed, and as the program gets it.
type shellWord struct {
	raw, text string
	quoted    bool
}

// shellWords splits a command line as a shell would, quotes and all.
func shellWords(line string) []shellWord {
	var words []shellWord
	var w shellWord
	var text strings.Builder
	start, quote := -1, rune(0)
	for i, r := range line + " " {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			text.WriteRune(r)
		case r == '\'' || r == '"':
			quote, w.quoted = r, true
			if start < 0 {
				start = i
			}
		case r == ' ' || r == '\t':
			if start >= 0 {
				w.raw, w.text = line[start:i], text.String()
				words = append(words, w)
			}
			w, start = shellWord{}, -1
			text.Reset()
		default:
			text.WriteRune(r)
			if start < 0 {
				start = i
			}
		}
	}
	return words
}

// agentState is what a session is doing. On the wire it is "active",
// "quiet" or "blocked", "" while it is not known; the agents' detection rules
// say "working", "idle" and "unknown", which read as the same states.
type agentState uint8

const (
	agentUnknown agentState = iota // not known; a screen that is not the live prompt
	agentIdle                      // quiet, or at its prompt
	agentWorking                   // producing output or computing
	agentBlocked                   // an agent waiting for an answer: an approval, a question
)

var agentStateNames = [...]string{agentUnknown: "", agentIdle: "quiet", agentWorking: "active", agentBlocked: "blocked"}

func (s agentState) String() string {
	if int(s) < len(agentStateNames) {
		return agentStateNames[s]
	}
	return ""
}

func (s agentState) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// ruleStates are the names the detection rules give states.
var ruleStates = map[string]agentState{"unknown": agentUnknown, "idle": agentIdle, "working": agentWorking}

func (s *agentState) UnmarshalText(b []byte) error {
	if i := slices.Index(agentStateNames[:], string(b)); i >= 0 {
		*s = agentState(i)
		return nil
	}
	v, ok := ruleStates[string(b)]
	if !ok {
		return fmt.Errorf("unknown state %q", b)
	}
	*s = v
	return nil
}
