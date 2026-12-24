//go:build gui

package app

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// The window is dark, light, or what the desktop is set to, and follows it
// while it runs. Each of the two has a colour scheme of its own.

const (
	themeDark   = "dark" // also what "" means
	themeLight  = "light"
	themeSystem = "system"
)

// themeChoice is which of the three is in force.
func (g *guiApp) themeChoice() string {
	name := g.settings.GUITheme
	if env := os.Getenv("LAM_GUI_THEME"); env != "" {
		name = env
	}
	switch name {
	case themeLight, themeSystem:
		return name
	}
	return themeDark
}

// darkNow is whether the window is to be dark.
func (g *guiApp) darkNow() bool {
	switch g.themeChoice() {
	case themeLight:
		return false
	case themeSystem:
		return !g.systemLight
	}
	return true
}

// schemeSetting is where the scheme of the dark or the light look is kept.
func (g *guiApp) schemeSetting(dark bool) *string {
	if dark {
		return &g.settings.GUISchemeDark
	}
	return &g.settings.GUISchemeLight
}

// currentTheme is the look the settings ask for.
func (g *guiApp) currentTheme() guiTheme {
	dark := g.darkNow()
	return schemeNamed(dark, *g.schemeSetting(dark)).theme()
}

// applyTheme gives the window the look the settings ask for.
func (g *guiApp) applyTheme() {
	g.th = g.currentTheme()
	for _, st := range g.panes {
		if gp, ok := st.(*guiPane); ok {
			gp.view.applyColors()
		}
	}
	g.styleWindow()
	if g.win != nil {
		g.win.Invalidate()
	}
	if g.themeChoice() == themeSystem {
		g.followSystem()
	}
}

// followSystem starts watching what the desktop is set to, once.
func (g *guiApp) followSystem() {
	if g.win == nil { // a test's window
		return
	}
	g.systemOnce.Do(func() {
		ctx, stop := context.WithCancel(context.Background())
		g.stopSystem = stop
		go watchSystemLight(ctx, func(light bool) {
			g.onUI(func() {
				if g.systemLight != light {
					g.systemLight = light
					g.applyTheme()
				}
			})
			g.wake()
		})
	})
}

// systemFollow is the part of guiApp that follows the desktop.
type systemFollow struct {
	systemLight bool // the desktop is set to light, as last heard
	systemOnce  sync.Once
	stopSystem  context.CancelFunc
}

// watchSystemLight tells set whether the desktop is light, now and each time
// that changes.
func watchSystemLight(ctx context.Context, set func(bool)) {
	if runtime.GOOS == "darwin" {
		for {
			out, _ := runFontTool("defaults", "read", "-g", "AppleInterfaceStyle") // it is not there when light
			set(!strings.Contains(string(out), "Dark"))
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}
	const portal, path = "org.freedesktop.portal.Desktop", "/org/freedesktop/portal/desktop"
	read := func() {
		out, err := runFontTool("gdbus", "call", "--session", "--dest", portal, "--object-path", path,
			"--method", "org.freedesktop.portal.Settings.Read", "org.freedesktop.appearance", "color-scheme")
		if light, ok := portalLight(string(out)); err == nil && ok {
			set(light)
			return
		}
		out, err = runFontTool("gsettings", "get", "org.gnome.desktop.interface", "color-scheme")
		if err == nil {
			set(!strings.Contains(string(out), "dark"))
		}
	}
	for {
		read()
		cmd := exec.CommandContext(ctx, "gdbus", "monitor", "--session", "--dest", portal, "--object-path", path)
		if out, err := cmd.StdoutPipe(); err == nil && cmd.Start() == nil {
			for lines := bufio.NewScanner(out); lines.Scan(); {
				if l := lines.Text(); strings.Contains(l, "SettingChanged") && strings.Contains(l, "color-scheme") {
					read()
				}
			}
			_ = cmd.Wait()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute): // no portal, or it went away
		}
	}
}

// portalLight reads the portal's answer, (<<uint32 1>>,): 1 asks for dark, 2
// for light, and 0 says there is no preference, which is a light desktop.
func portalLight(out string) (light, ok bool) {
	_, v, ok := strings.Cut(out, "uint32 ")
	if !ok || v == "" {
		return false, false
	}
	return v[0] != '1', true
}
