//go:build gui

package app

import (
	"math"
	"testing"
)

// Every icon's path data reads, and stays on Lucide's 24-unit grid.
func TestIconsParse(t *testing.T) {
	for id := range iconSource {
		segs := iconPath(id)
		if len(segs) == 0 {
			t.Errorf("icon %d is empty", id)
		}
		for _, s := range segs {
			if s.p.X < -0.5 || s.p.X > 24.5 || s.p.Y < -0.5 || s.p.Y > 24.5 {
				t.Errorf("icon %d leaves the grid at %v", id, s.p)
			}
		}
	}
	if iconError != nil {
		t.Fatal(iconError)
	}
}

// A circle drawn as two arcs comes back to where it started, through the far
// side.
func TestArcToCubics(t *testing.T) {
	segs, err := parseSVGPath(lucideCircle(12, 12, 8))
	if err != nil {
		t.Fatal(err)
	}
	minX := float32(math.MaxFloat32)
	for _, s := range segs {
		if s.op != 'Z' {
			minX = min(minX, s.p.X)
		}
	}
	if last := segs[len(segs)-2].p; math.Abs(float64(last.X-20)) > 1e-3 || math.Abs(float64(last.Y-12)) > 1e-3 {
		t.Fatalf("the circle ends at %v", last)
	}
	if math.Abs(float64(minX-4)) > 1e-3 {
		t.Fatalf("the circle reaches x=%v, want 4", minX)
	}
}
