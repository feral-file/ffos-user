package dp1_test

import (
	"testing"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
)

const arweaveTx = "wbxjJ0Efy1maLoecZbJrZ20cGcunBHsZcBUXDDtIL0Y"

func TestArweaveSourceMapsAndIsIdempotent(t *testing.T) {
	mapped := dp1.ArweaveSource("ar://" + arweaveTx)
	assert.Equal(t, "https://yg6ggj2bd7fvtgroq6oglmtlm5wrygolu4chwglqculqyo2if5da.arweave.invalid/", mapped)
	assert.Equal(t, mapped, dp1.ArweaveSource(mapped))
	assert.Equal(t, mapped, dp1.DeviceLocalSource("ar://"+arweaveTx))
	assert.Equal(t, []string{mapped}, dp1.DeviceLocalSourceVariants("ar://"+arweaveTx))
	assert.True(t, dp1.SameDeviceLocalWork("ar://"+arweaveTx, mapped))

	// A manifest path stays an unmapped ar:// source the kiosk cannot load.
	manifest := "ar://" + arweaveTx + "/index.html"
	assert.Equal(t, manifest, dp1.ArweaveSource(manifest))
	assert.Nil(t, dp1.DeviceLocalSourceVariants(manifest))
	assert.False(t, dp1.SameDeviceLocalWork(manifest, mapped))
}

func TestDeviceLocalMappingRewritesArweaveItems(t *testing.T) {
	items := []dp1playlist.PlaylistItem{{ID: "a", Source: "ar://" + arweaveTx}, {ID: "b", Source: "https://x.example/y.png"}}
	got := dp1.DeviceLocalSource(items[0].Source)
	assert.Equal(t, dp1.ArweaveSource(items[0].Source), got)
	assert.Equal(t, "https://x.example/y.png", dp1.DeviceLocalSource(items[1].Source))
}
