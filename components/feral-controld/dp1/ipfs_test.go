package dp1_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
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
	assert.True(t, contentpath.IsIPFSSourceURL(dp1.DeviceLocalSource(link)), "a gateway link naming a CID is read by the device")
}

func TestIPFSSourceReadsGatewayLinksUnlessOff(t *testing.T) {
	const link = "https://ipfs.io/ipfs/QmYwAPJzv5CZsnA625s3Xf2nemtYgPpHdWEz79ojWnPbdG?seed=1"
	dp1.SetReadGatewayLinks(false)
	assert.Equal(t, link, dp1.IPFSSource(link))
	dp1.SetReadGatewayLinks(true)
	mapped := dp1.IPFSSource(link)
	assert.True(t, contentpath.IsIPFSSourceURL(mapped), mapped)
	assert.True(t, dp1.SameIPFSWork(link, mapped))
}
