package screenshot

import (
	"errors"
	"image"
	"time"
)

// ArtworkFrame is a capture of the artwork on the wall, for the media-health
// render check (feral-file/ffos-user#392): the frame clipped to the active
// artwork element and downscaled, and the rectangles inside it that the
// player's own UI covers. The frame never leaves the device; the caller
// keeps only what it classifies (a variance and a perceptual hash).
type ArtworkFrame struct {
	Image image.Image
	// Masks are the player's UI over the artwork (the title label), in
	// Image's pixel coordinates.
	Masks []image.Rectangle
	// Clipped is false when no artwork element was found and the whole
	// viewport was captured instead.
	Clipped    bool
	CapturedAt time.Time
}

// ErrCovered means something other than the artwork is drawn over its
// center — the player's loading overlay or error modal, a setup or pairing
// overlay — so there is nothing to judge.
var ErrCovered = errors.New("artwork is covered by a player overlay")
