//go:build gui && !darwin

package app

import "gioui.org/io/event"

// Elsewhere lam draws its own title bar, which already follows the theme.

const macButtonsW = 0

// nativeWindow holds nothing and does nothing: there is no native title bar
// to style. guiApp embeds it.
type nativeWindow struct{}

func (nativeWindow) platformEvent(event.Event) {}
func (nativeWindow) styleWindow()              {}
func (nativeWindow) placeWindowButtons()       {}
