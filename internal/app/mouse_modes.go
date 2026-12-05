package app

import (
	"sync/atomic"

	"github.com/charmbracelet/x/ansi"
)

type mouseModeTracker struct {
	modes atomic.Uint32
}

func (tracker *mouseModeTracker) Update(mode ansi.Mode, enabled bool) bool {
	bit := mouseTrackingModeBit(mode)
	if bit == 0 {
		return false
	}
	for {
		current := tracker.modes.Load()
		next := current &^ bit
		if enabled {
			next = current | bit
		}
		if current == next {
			return false
		}
		if tracker.modes.CompareAndSwap(current, next) {
			return true
		}
	}
}

func mouseTrackingModeBit(mode ansi.Mode) uint32 {
	switch mode {
	case ansi.ModeMouseX10:
		return 1 << 0
	case ansi.ModeMouseNormal:
		return 1 << 1
	case ansi.ModeMouseHighlight:
		return 1 << 2
	case ansi.ModeMouseButtonEvent:
		return 1 << 3
	case ansi.ModeMouseAnyEvent:
		return 1 << 4
	default:
		return 0
	}
}
