//go:build gui && (!linux || android)

package app

// Without FreeType (Android, macOS for now) glyphs come from x/image, which
// draws them unhinted.
type ftFace = xFace

func openFTFace(*fontFile, float64, bool, bool) *ftFace { return nil }
