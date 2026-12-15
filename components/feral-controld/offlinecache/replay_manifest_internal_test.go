package offlinecache

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestReplayDeadline(t *testing.T) {
	rec := ItemRecord{Automatic: true, Resources: []Resource{
		{FreshUntil: time.Unix(30, 0)}, {FreshUntil: time.Unix(10, 900)}, {FreshUntil: time.Unix(20, 0)},
	}}
	require.Equal(t, int64(10), resolveReplay(&rec).OnlineUntil)
	rec.Resources[2].FreshUntil = time.Time{}
	require.Zero(t, resolveReplay(&rec).OnlineUntil)
}

func TestReplayBrowserSafety(t *testing.T) {
	var rec ItemRecord
	rec.Item.Source = "https://example.com/"
	rec.Resources = []Resource{{BrowserPolicyVersion: 2}, {Method: "POST"}}
	require.Equal(t, "allow", resolveReplay(&rec).Web)
	rec.Resources[1].Method = "OPTIONS"
	require.Equal(t, "needsRecapture", resolveReplay(&rec).Web)
	rec.Capsule = &CapsuleRecord{}
	require.Equal(t, "reject", resolveReplay(&rec).Web)
	rec.Capsule = nil
	for _, source := range []string{"https://work.ONCHFS.invalid:443/", "https://work.web3.invalid/", "https://work.capsule.invalid/", "ipfs://work"} {
		rec.Item.Source = source
		require.Equal(t, "reject", resolveReplay(&rec).Web, source)
	}
}
