package screenshot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image/png"
	"math"
	"time"
)

const (
	// MaxDimension caps caller-controlled output dimensions before Chromium allocates
	// the screenshot surface. MaxPixels is the companion aggregate cap.
	MaxDimension = 4096
	// MaxPixels permits a full 3840x2160 (4K UHD) surface while preventing a
	// caller from turning two individually valid 4096-pixel edges into a 4096-square
	// allocation. One-axis bounds are scaled down to this budget when necessary.
	MaxPixels = 3840 * 2160

	// CaptureTimeout bounds the output query, the compositor capture, and PNG
	// encoding.
	CaptureTimeout = 10 * time.Second

	// One response is single-flight through HTTP delivery. At MaxPixels, an
	// 8-bit RGBA scanline surface is about 32 MiB; 40 MiB leaves bounded PNG
	// framing/DEFLATE headroom.
	maxScreenshotBytes = 40 << 20
	// Full PNG decoding is required to validate IDAT data and chunk checksums.
	// Bound the decoded surface first so malformed metadata cannot force an
	// unbounded allocation. Native and custom captures share the same 4K-UHD
	// pixel budget even when their edge lengths differ.
	maxDecodedPixels = MaxPixels
)

var (
	// ErrBusy means another screenshot is already consuming the capture surface.
	ErrBusy = errors.New("screenshot capture is busy")
	// ErrUnavailable means Chromium does not currently expose exactly one page target.
	ErrUnavailable = errors.New("chromium screenshot target is unavailable")
	// ErrInvalidImage means Chromium returned malformed or out-of-bounds PNG data.
	ErrInvalidImage = errors.New("chromium returned an invalid screenshot")
)

// Bounds defines an optional output bounding box. A zero edge is derived from
// the other edge and the viewport ratio; two zero edges request native size
// unless the viewport must be downscaled to the edge or pixel safety budget.
type Bounds struct {
	Width  int
	Height int
}

// Image is a validated PNG capture and its evidence metadata.
type Image struct {
	Data       []byte
	Width      int
	Height     int
	SHA256     string
	CapturedAt time.Time
}

// Capturer is the observation-only capture used by the Hub screenshot route.
// It intentionally does not share the player command connection: PNG encoding
// or a stuck capture must not block playback commands and status polls.
type Capturer interface {
	Capture(ctx context.Context, bounds Bounds) (*Image, error)
}

// ArtworkCapturer captures only the artwork on the wall, with the player's
// UI over it reported as masks (artwork.go). A separate interface so the hub,
// which serves whole screenshots, does not depend on it.
type ArtworkCapturer interface {
	CaptureArtwork(ctx context.Context, maxEdge int) (*ArtworkFrame, error)
}

func validateBounds(bounds Bounds) error {
	if bounds.Width < 0 || bounds.Height < 0 {
		return fmt.Errorf("screenshot dimensions cannot be negative")
	}
	if bounds.Width > MaxDimension || bounds.Height > MaxDimension {
		return fmt.Errorf("screenshot dimensions cannot exceed %d pixels", MaxDimension)
	}
	if bounds.Width > 0 && bounds.Height > 0 && bounds.Width > MaxPixels/bounds.Height {
		return fmt.Errorf("screenshot bounds cannot exceed %d pixels", MaxPixels)
	}
	return nil
}

func fitDimensions(nativeWidth, nativeHeight int, bounds Bounds) (int, int, float64, error) {
	if nativeWidth <= 0 || nativeHeight <= 0 {
		return 0, 0, 0, fmt.Errorf("%w: invalid native viewport %dx%d", ErrInvalidImage, nativeWidth, nativeHeight)
	}
	if err := validateBounds(bounds); err != nil {
		return 0, 0, 0, err
	}

	scale := 1.0
	switch {
	case bounds.Width > 0 && bounds.Height > 0:
		scale = math.Min(float64(bounds.Width)/float64(nativeWidth), float64(bounds.Height)/float64(nativeHeight))
	case bounds.Width > 0:
		scale = float64(bounds.Width) / float64(nativeWidth)
	case bounds.Height > 0:
		scale = float64(bounds.Height) / float64(nativeHeight)
	}
	// Apply the resource budget before Chromium allocates the output surface.
	// This also covers an omitted bounding box: native output is preserved when
	// it fits, while an oversized native viewport is uniformly downscaled.
	scale = min(
		scale,
		float64(MaxDimension)/float64(nativeWidth),
		float64(MaxDimension)/float64(nativeHeight),
		math.Sqrt(float64(MaxPixels)/(float64(nativeWidth)*float64(nativeHeight))),
	)

	width := max(1, int(math.Round(float64(nativeWidth)*scale)))
	height := max(1, int(math.Round(float64(nativeHeight)*scale)))
	// Rounding both axes can put the result a few pixels over the aggregate
	// budget. Tighten scale from an integer-safe width so Chromium receives a
	// proportional scale whose rounded output remains inside MaxPixels.
	if width > MaxPixels/height {
		width = MaxPixels / height
		scale = float64(width) / float64(nativeWidth)
		height = max(1, int(math.Round(float64(nativeHeight)*scale)))
	}
	if bounds.Width > 0 {
		width = min(width, bounds.Width)
	}
	if bounds.Height > 0 {
		height = min(height, bounds.Height)
	}
	return width, height, scale, nil
}

func validatePNG(data []byte, bounds Bounds) (*Image, error) {
	if len(data) > maxScreenshotBytes {
		return nil, fmt.Errorf("%w: image exceeds %d bytes", ErrInvalidImage, maxScreenshotBytes)
	}

	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: decode PNG metadata: %w", ErrInvalidImage, err)
	}
	if config.Width <= 0 || config.Height <= 0 {
		return nil, fmt.Errorf("%w: image has invalid dimensions %dx%d", ErrInvalidImage, config.Width, config.Height)
	}
	if config.Width > MaxDimension || config.Height > MaxDimension {
		return nil, fmt.Errorf(
			"%w: image dimensions %dx%d exceed the %d-pixel edge limit",
			ErrInvalidImage,
			config.Width,
			config.Height,
			MaxDimension,
		)
	}
	if config.Width > maxDecodedPixels/config.Height {
		return nil, fmt.Errorf(
			"%w: image dimensions %dx%d exceed the %d-pixel decode limit",
			ErrInvalidImage,
			config.Width,
			config.Height,
			maxDecodedPixels,
		)
	}
	if bounds.Width > 0 && config.Width > bounds.Width {
		return nil, fmt.Errorf("%w: image width %d exceeds requested bound %d", ErrInvalidImage, config.Width, bounds.Width)
	}
	if bounds.Height > 0 && config.Height > bounds.Height {
		return nil, fmt.Errorf("%w: image height %d exceeds requested bound %d", ErrInvalidImage, config.Height, bounds.Height)
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		return nil, fmt.Errorf("%w: fully decode PNG: %w", ErrInvalidImage, err)
	}

	digest := sha256.Sum256(data)
	return &Image{
		Data:       data,
		Width:      config.Width,
		Height:     config.Height,
		SHA256:     hex.EncodeToString(digest[:]),
		CapturedAt: time.Now().UTC(),
	}, nil
}
