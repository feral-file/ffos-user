package contentpath_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

const (
	ipfsV0 = "QmfLEdx86ZWbktM3ZQy8P19M5xJrnwwN9U95iZHs5X48zk"
	ipfsV1 = "bafybeicv3y2hxzao6arvz64vkrviw4ghzrzowsx2kgyfzdqpjajjfuoptm"
)

func TestParseIPFS(t *testing.T) {
	v1, ok := contentpath.ParseIPFS("ipfs://" + ipfsV1 + "/27/1x.gif")
	require.True(t, ok)
	assert.Equal(t, "https://"+ipfsV1+".ipfs.invalid/27/1x.gif", v1.SourceURL())

	v0, ok := contentpath.ParseIPFS("ipfs://" + ipfsV0)
	require.True(t, ok)
	assert.Len(t, v0.CID(), 36)
	assert.Equal(t, byte('b'), v0.Label[0], "a CIDv0 is spelled as CIDv1 in the host")

	again, ok := contentpath.ParseIPFS("ipfs://ipfs/" + ipfsV0)
	require.True(t, ok)
	assert.Equal(t, v0, again)

	for _, raw := range []string{
		"ipfs://" + ipfsV1 + "/a b/?seed=1&x=%20#frag",
		"ipfs://" + ipfsV0 + "/dir/",
		"ipfs://" + ipfsV0 + "?",
	} {
		r, ok := contentpath.ParseIPFS(raw)
		require.True(t, ok, raw)
		back, ok := contentpath.ParseIPFSSourceURL(r.SourceURL())
		require.True(t, ok, raw)
		assert.Equal(t, r, back, raw)
		assert.Equal(t, contentpath.SchemeIPFS, contentpath.DeviceLocalSourceScheme(r.SourceURL()))
	}

	for _, raw := range []string{
		"ipfs://", "ipfs://nope", "https://ipfs.io/ipfs/" + ipfsV0,
		"ipfs://" + ipfsV0 + "/../x", "ipfs://" + ipfsV0 + "/a//b", "ipfs://" + ipfsV0 + "/%2e%2e",
	} {
		_, ok := contentpath.ParseIPFS(raw)
		assert.False(t, ok, raw)
	}
}

func TestParseGatewayIPFS(t *testing.T) {
	const cid = "QmYwAPJzv5CZsnA625s3Xf2nemtYgPpHdWEz79ojWnPbdG"
	want, ok := contentpath.ParseIPFS("ipfs://" + cid + "/a/b.html?fxhash=oo%20x#f")
	require.True(t, ok)
	label := want.Label
	for _, link := range []string{
		"https://ipfs.io/ipfs/" + cid + "/a/b.html?fxhash=oo%20x#f",
		"http://ipfs.io/ipfs/ipfs/" + cid + "/a/b.html?fxhash=oo%20x#f",
		"https://any.host:8443//ipfs/" + cid + "/a/b.html?fxhash=oo%20x#f",
		"https://" + label + ".ipfs.dweb.link/a/b.html?fxhash=oo%20x#f",
	} {
		got, ok := contentpath.ParseGatewayIPFS(link)
		require.True(t, ok, link)
		assert.Equal(t, want, got, link)
	}
	withFragment, ok := contentpath.ParseGatewayIPFS("https://ipfs.io/ipfs/" + cid + "#a?b")
	require.True(t, ok)
	assert.Equal(t, "a?b", withFragment.Fragment)
	assert.False(t, withFragment.HasQuery)
	for _, link := range []string{
		"ipfs://" + cid,
		"https://example.com/ipfs/not-a-cid",
		"https://example.com/art/" + cid,
		"https://user@ipfs.io/ipfs/" + cid,
		want.SourceURL(),
		"https://x.onchfs.invalid/ipfs/" + cid,
		"https://ipfs.io/ipfs/" + cid + "/../x",
	} {
		_, ok := contentpath.ParseGatewayIPFS(link)
		assert.False(t, ok, link)
	}
}
