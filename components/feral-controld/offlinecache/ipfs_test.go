package offlinecache_test

import (
	"context"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/ipfs"
	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
	"github.com/feral-file/ffos-user/components/feral-controld/onchfs"
)

type fakeIPFSResolver struct{ tree *onchfs.Tree }

func (r fakeIPFSResolver) Resolve(context.Context, ipfs.Request) (*onchfs.Tree, error) {
	return r.tree, nil
}

func TestIPFSMaterializerStoresTheTreeAndTheEntry(t *testing.T) {
	ts := setupReplay(t, offlinecache.MissPolicyFailClosed)
	defer ts.ctrl.Finish()
	ref, ok := contentpath.ParseIPFS("ipfs://QmfLEdx86ZWbktM3ZQy8P19M5xJrnwwN9U95iZHs5X48zk/?seed=7")
	require.True(t, ok)
	source := ref.SourceURL()
	ctx, cancel := context.WithCancel(context.Background())
	m := offlinecache.NewDeviceLocalMaterializer(offlinecache.DeviceLocalMaterializerConfig{
		Store: ts.store, Logger: zaptest.NewLogger(t), Base: ctx,
		IPFS: fakeIPFSResolver{&onchfs.Tree{Files: map[string]*onchfs.File{
			"index.html": {Plain: []byte("<html></html>"), ContentType: "text/html"},
			"js/a.js":    {Plain: []byte("1"), ContentType: "text/javascript"},
		}}},
	})
	t.Cleanup(func() { cancel(); m.DrainForTest() })

	require.Equal(t, 1, m.Ensure(context.Background(), []dp1playlist.PlaylistItem{{ID: "a", Source: source}}, 5*time.Second))
	rec, err := ts.store.LoadItem(offlinecache.SourceKey(source))
	require.NoError(t, err)
	urls := map[string]bool{}
	for _, res := range rec.Resources {
		urls[res.URL] = true
	}
	for _, want := range []string{ref.Origin() + "/?seed=7", ref.Origin() + "/", ref.Origin() + "/index.html", ref.Origin() + "/js/a.js"} {
		assert.True(t, urls[want], want)
	}
}
