//go:build gui

package app

import (
	"image"
	"testing"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

func TestSidebarAgentIcons(t *testing.T) {
	for _, launcher := range supportedLaunchers {
		t.Run(launcher, func(t *testing.T) {
			agent := sidebarAgent(sessionInfo{Command: launcher})
			if agent.name == "" || agent.mark.Size() != image.Pt(64, 64) {
				t.Fatalf("icon for %q has name %q and size %v", launcher, agent.name, agent.mark.Size())
			}
			gtx := layout.Context{Ops: new(op.Ops), Metric: unit.Metric{PxPerDp: 1.5}}
			if !agent.draw(gtx, image.Rect(10, 4, 37, 31)) {
				t.Fatal("agent icon fell back to the session square")
			}
		})
	}
}

func TestSidebarAgentIconFollowsForegroundProgram(t *testing.T) {
	session := sessionInfo{Name: "workstation:my-terminal", Command: "zsh", Shell: true}
	if got := sidebarAgent(session).name; got != "" {
		t.Fatalf("idle shell has agent icon %q", got)
	}
	session.Command = "claude-code"
	if got := sidebarAgent(session).name; got != "Claude Code" {
		t.Fatalf("foreground Claude icon = %q", got)
	}
	session.Command, session.Agent = "zsh", "claude"
	if got := sidebarAgent(session).name; got != "" {
		t.Fatalf("shell still has agent icon %q after Claude exited", got)
	}
	session.Command, session.Agent, session.Name = "vim", "", "claude-demo"
	if got := sidebarAgent(session).name; got != "" {
		t.Fatalf("session name selected agent icon %q", got)
	}
}
