package dp1_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
)

func TestIPFSSourceMapsOnlyTheScheme(t *testing.T) {
	const cid = "bafybeicv3y2hxzao6arvz64vkrviw4ghzrzowsx2kgyfzdqpjajjfuoptm"
	mapped := dp1.IPFSSource("ipfs://" + cid + "/27/1x.gif")
	assert.Equal(t, "https://"+cid+".ipfs.invalid/27/1x.gif", mapped)
	assert.Equal(t, mapped, dp1.DeviceLocalSource("ipfs://"+cid+"/27/1x.gif"))
	assert.Equal(t, mapped, dp1.DeviceLocalSource(mapped))
	assert.Equal(t, []string{mapped}, dp1.DeviceLocalSourceVariants("ipfs://"+cid+"/27/1x.gif"))
	assert.True(t, dp1.SameDeviceLocalWork("ipfs://"+cid+"/27/1x.gif", mapped))

	link := "https://ipfs.io/ipfs/" + cid + "/27/1x.gif"
	assert.Equal(t, link, dp1.DeviceLocalSource(link), "a gateway link is loaded from its gateway, as before")
}
