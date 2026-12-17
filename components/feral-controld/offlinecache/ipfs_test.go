package offlinecache_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/ipfs"
	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
)

type fakeIPFSResolver struct{ tree *ipfs.Tree }

func (r fakeIPFSResolver) Resolve(context.Context, ipfs.Request) (*ipfs.Tree, error) {
	return r.tree, nil
}

func ipfsFile(t *testing.T, body, contentType string) ipfs.File {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f")
	require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	sum := sha256.Sum256([]byte(body))
	return ipfs.File{Path: p, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body)), ContentType: contentType}
}

func TestIPFSMaterializerStoresTheTreeAndTheEntry(t *testing.T) {
	store, _ := newTestStore(t)
	ref, ok := contentpath.ParseIPFS("ipfs://QmfLEdx86ZWbktM3ZQy8P19M5xJrnwwN9U95iZHs5X48zk/?seed=7")
	require.True(t, ok)
	source := ref.SourceURL()
	ctx, cancel := context.WithCancel(context.Background())
	m := offlinecache.NewDeviceLocalMaterializer(offlinecache.DeviceLocalMaterializerConfig{
		Store: store, Logger: zaptest.NewLogger(t), Base: ctx,
		IPFS: fakeIPFSResolver{&ipfs.Tree{Files: map[string]ipfs.File{
			"index.html": ipfsFile(t, "<html></html>", "text/html"),
			"js/a.js":    ipfsFile(t, "1", "text/javascript"),
		}}},
	})
	t.Cleanup(func() { cancel(); m.DrainForTest() })

	require.Equal(t, 1, m.Ensure(context.Background(), []dp1playlist.PlaylistItem{{ID: "a", Source: source}}, 5*time.Second))
	rec, err := store.LoadItem(offlinecache.SourceKey(source))
	require.NoError(t, err)
	urls := map[string]bool{}
	for _, res := range rec.Resources {
		urls[res.URL] = true
		if res.SHA256 != "" {
			_, err := store.ReadBlob(res.SHA256)
			assert.NoError(t, err, res.URL)
		}
	}
	for _, want := range []string{ref.Origin() + "/?seed=7", ref.Origin() + "/", ref.Origin() + "/index.html", ref.Origin() + "/js/a.js"} {
		assert.True(t, urls[want], want)
	}
}

type countingIPFSResolver struct {
	fakeIPFSResolver
	calls atomic.Int32
}

func (r *countingIPFSResolver) Resolve(ctx context.Context, req ipfs.Request) (*ipfs.Tree, error) {
	r.calls.Add(1)
	return r.fakeIPFSResolver.Resolve(ctx, req)
}

// A work near its expiry is kept from the bytes on disk, without a fetch; a
// damaged copy is fetched again.
func TestIPFSMaterializerExtendsAStoredWorkWithoutReading(t *testing.T) {
	store, _ := newTestStore(t)
	ref, ok := contentpath.ParseIPFS("ipfs://QmfLEdx86ZWbktM3ZQy8P19M5xJrnwwN9U95iZHs5X48zk/")
	require.True(t, ok)
	source := ref.SourceURL()
	resolver := &countingIPFSResolver{fakeIPFSResolver: fakeIPFSResolver{&ipfs.Tree{Files: map[string]ipfs.File{
		"index.html": ipfsFile(t, "<html></html>", "text/html"),
	}}}}
	ctx, cancel := context.WithCancel(context.Background())
	m := offlinecache.NewDeviceLocalMaterializer(offlinecache.DeviceLocalMaterializerConfig{
		Store: store, IPFS: resolver, Logger: zaptest.NewLogger(t), Base: ctx,
	})
	t.Cleanup(func() { cancel(); m.DrainForTest() })
	items := []dp1playlist.PlaylistItem{{ID: "a", Source: source}}
	require.Equal(t, 1, m.Ensure(context.Background(), items, 5*time.Second))

	age := func() *offlinecache.ItemRecord {
		rec, err := store.LoadItem(offlinecache.SourceKey(source))
		require.NoError(t, err)
		for i := range rec.Resources {
			rec.Resources[i].FreshUntil = time.Now().Add(time.Hour)
		}
		require.NoError(t, store.SaveItem(rec))
		return rec
	}
	rec := age()
	require.Equal(t, 1, m.Ensure(context.Background(), items, 5*time.Second))
	assert.Equal(t, int32(1), resolver.calls.Load(), "the stored bytes were enough")
	after, err := store.LoadItem(offlinecache.SourceKey(source))
	require.NoError(t, err)
	assert.True(t, after.Resources[0].FreshUntil.After(time.Now().Add(20*24*time.Hour)))

	age()
	require.NoError(t, os.WriteFile(store.BlobPath(rec.Resources[0].SHA256), []byte("damaged"), 0o600))
	require.Equal(t, 1, m.Ensure(context.Background(), items, 5*time.Second))
	assert.Equal(t, int32(2), resolver.calls.Load(), "a damaged copy is read again")
}
