//go:build gui && !darwin

package app

import "gioui.org/io/event"

// Elsewhere lam draws its own title bar, which already follows the theme.

const macButtonsW = 0

func (g *guiApp) platformEvent(event.Event) {}
func (g *guiApp) styleWindow()              {}
func (g *guiApp) placeWindowButtons()       {}
