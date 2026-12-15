package screenshot

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFitDimensions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		nativeWidth  int
		nativeHeight int
		bounds       Bounds
		wantWidth    int
		wantHeight   int
		wantScale    float64
	}{
		{
			name:         "native size without bounds",
			nativeWidth:  1920,
			nativeHeight: 1080,
			bounds:       Bounds{},
			wantWidth:    1920,
			wantHeight:   1080,
			wantScale:    1,
		},
		{
			name:         "oversized native viewport is scaled before capture",
			nativeWidth:  7680,
			nativeHeight: 4320,
			bounds:       Bounds{},
			wantWidth:    3840,
			wantHeight:   2160,
			wantScale:    0.5,
		},
		{
			name:         "width only",
			nativeWidth:  1920,
			nativeHeight: 1080,
			bounds:       Bounds{Width: 800},
			wantWidth:    800,
			wantHeight:   450,
			wantScale:    800.0 / 1920.0,
		},
		{
			name:         "height only",
			nativeWidth:  1920,
			nativeHeight: 1080,
			bounds:       Bounds{Height: 600},
			wantWidth:    1067,
			wantHeight:   600,
			wantScale:    600.0 / 1080.0,
		},
		{
			name:         "square box preserves landscape ratio",
			nativeWidth:  1920,
			nativeHeight: 1080,
			bounds:       Bounds{Width: 800, Height: 800},
			wantWidth:    800,
			wantHeight:   450,
			wantScale:    800.0 / 1920.0,
		},
		{
			name:         "portrait box is height limited",
			nativeWidth:  1080,
			nativeHeight: 1920,
			bounds:       Bounds{Width: 1000, Height: 600},
			wantWidth:    338,
			wantHeight:   600,
			wantScale:    600.0 / 1920.0,
		},
		{
			name:         "single bound cannot exceed aggregate pixel budget",
			nativeWidth:  1080,
			nativeHeight: 1920,
			bounds:       Bounds{Width: MaxDimension},
			wantWidth:    2160,
			wantHeight:   3840,
			wantScale:    2,
		},
		{
			name:         "full 4k UHD box is deliverable",
			nativeWidth:  3840,
			nativeHeight: 2160,
			bounds:       Bounds{Width: 3840, Height: 2160},
			wantWidth:    3840,
			wantHeight:   2160,
			wantScale:    1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			width, height, scale, err := fitDimensions(tt.nativeWidth, tt.nativeHeight, tt.bounds)

			require.NoError(t, err)
			assert.Equal(t, tt.wantWidth, width)
			assert.Equal(t, tt.wantHeight, height)
			assert.InDelta(t, tt.wantScale, scale, 0.000001)
		})
	}
}

func TestFitDimensionsRejectsBoxAbovePixelBudget(t *testing.T) {
	_, _, _, err := fitDimensions(4096, 4096, Bounds{Width: 4096, Height: 4096})

	require.Error(t, err)
	assert.ErrorContains(t, err, "cannot exceed 8294400 pixels")
}

func TestFitDimensionsRoundingStaysInsidePixelBudget(t *testing.T) {
	width, height, _, err := fitDimensions(4001, 2003, Bounds{Width: MaxDimension})

	require.NoError(t, err)
	assert.LessOrEqual(t, width*height, MaxPixels)
}

func TestCaptureMemoryBudgetCarriesMaximumSurface(t *testing.T) {
	// Four color bytes plus one PNG filter byte per maximum-length scanline.
	maxRawScanlines := MaxPixels*4 + MaxDimension
	assert.Less(t, maxRawScanlines, maxScreenshotBytes)
}

func TestValidatePNGRejectsTruncatedPNG(t *testing.T) {
	fullPNG := makePNG(t, 32, 18)
	truncatedPNG := fullPNG[:len(fullPNG)-12] // Remove the required IEND chunk.

	_, configErr := png.DecodeConfig(bytes.NewReader(truncatedPNG))
	require.NoError(t, configErr, "regression fixture must pass metadata-only validation")

	_, err := validatePNG(truncatedPNG, Bounds{})

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrInvalidImage)
}

func TestValidatePNGRejectsOversizedDeclaredSurface(t *testing.T) {
	data := pngWithDeclaredDimensions(t, 3000, 3000)

	_, err := validatePNG(data, Bounds{})

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrInvalidImage)
	assert.ErrorContains(t, err, "pixel decode limit")
}

func TestValidatePNGRejectsOversizedDeclaredEdge(t *testing.T) {
	data := pngWithDeclaredDimensions(t, MaxDimension+1, 1)

	_, err := validatePNG(data, Bounds{})

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrInvalidImage)
	assert.ErrorContains(t, err, "edge limit")
}

func makePNG(t *testing.T, width, height int) []byte {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, width, height))
	img.Set(0, 0, color.RGBA{R: 0xff, A: 0xff})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func pngWithDeclaredDimensions(t *testing.T, width, height uint32) []byte {
	t.Helper()

	data := makePNG(t, 1, 1)
	binary.BigEndian.PutUint32(data[16:20], width)
	binary.BigEndian.PutUint32(data[20:24], height)
	binary.BigEndian.PutUint32(data[29:33], crc32.ChecksumIEEE(data[12:29]))
	return data
}
