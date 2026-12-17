package offlinecache_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/ipfs"
	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
)

const (
	ipfsCID    = "QmW4RJZRe81bNqPc24Pd4uuDG86PoiBiVkfZV5AwdfqNBi"
	ipfsCIDb32 = "bafybeidswufvlpcqy4yzsr5wbbvbippr4afxc2dyoo6th2istbmuuqyeye"
)

type fakeIPFS struct {
	mu    sync.Mutex
	files map[string]string
	err   error
	order []string
	gate  chan struct{}
	// full, when set, is asked before each read and may refuse it.
	full func() error
}

func (f *fakeIPFS) Fetch(ctx context.Context, ref contentpath.IPFSRef, dir string) (*ipfs.Tree, error) {
	f.mu.Lock()
	f.order = append(f.order, ref.Query)
	err := f.err
	f.mu.Unlock()
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err == nil && f.full != nil {
		err = f.full()
	}
	if err != nil {
		return nil, err
	}
	tree := &ipfs.Tree{Files: map[string]ipfs.File{}}
	for p, body := range f.files {
		disk := filepath.Join(dir, hex.EncodeToString([]byte(p))+"f")
		if err := os.WriteFile(disk, []byte(body), 0o600); err != nil {
			return nil, err
		}
		sum := sha256.Sum256([]byte(body))
		tree.Files[p] = ipfs.File{Disk: disk, Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]), ContentType: "text/html"}
	}
	return tree, nil
}

func (f *fakeIPFS) fetched() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.order...)
}

func ipfsLocal(t *testing.T, source string) string {
	t.Helper()
	local, ok := contentpath.IPFSLocalSource(source)
	require.True(t, ok)
	return local
}

func TestIPFSWorkIsStoredUnderItsAddress(t *testing.T) {
	store, _ := newTestStore(t)
	staging := filepath.Join(t.TempDir(), "incoming")
	require.NoError(t, os.MkdirAll(filepath.Join(staging, "left-by-a-crash"), 0o700))
	reader := &fakeIPFS{files: map[string]string{"index.html": "page", "lib/p5.js": "lib"}}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: staging})

	source := "https://ipfs.io/ipfs/" + ipfsCID + "/?fxhash=op"
	other := "https://ipfs.raribleuserdata.com/ipfs/" + ipfsCIDb32 + "?fxhash=op"
	items := []dp1playlist.PlaylistItem{{Source: source}, {Source: other}}
	start := time.Now()
	m.Ensure(t.Context(), items, 10*time.Second)
	assert.Less(t, time.Since(start), 5*time.Second, "a display request never waits for IPFS")
	assert.Equal(t, source, items[0].Source, "the caller's items are untouched")

	local := ipfsLocal(t, source)
	require.Eventually(t, func() bool { _, err := store.LoadItem(offlinecache.SourceKey(local)); return err == nil }, 5*time.Second, 10*time.Millisecond)
	rec, err := store.LoadItem(offlinecache.SourceKey(local))
	require.NoError(t, err)
	assert.Equal(t, local, rec.Item.Source, "the player checks the record names what it asked for")
	assert.True(t, rec.Automatic && rec.Coverage.Complete)
	for _, u := range []string{local, "https://" + ipfsCIDb32 + ".ipfs.invalid/lib/p5.js"} {
		res, ok := rec.ResourceByURL(u)
		require.True(t, ok, u)
		assert.Equal(t, 9999, res.FreshUntil.Year(), "content cannot go stale under its address")
		_, err := store.BlobSize(res.SHA256)
		require.NoError(t, err)
	}
	assert.Len(t, reader.fetched(), 1, "two gateways, one work")

	m.Ensure(t.Context(), items, 0)
	m.DrainForTest()
	assert.Len(t, reader.fetched(), 1, "a stored work is not fetched again")
	left, err := os.ReadDir(staging)
	require.NoError(t, err)
	assert.Empty(t, left, "staged files are gone, the last run's included")

	// What the player reads: an online plan that has not lapsed.
	raw, err := os.ReadFile(filepath.Join(storeRoot(t, store), "items", offlinecache.SourceKey(local)+".json"))
	require.NoError(t, err)
	var saved struct {
		Replay struct {
			Online, Offline, Web string
			OnlineUntil          int64
		} `json:"replayV1"`
	}
	require.NoError(t, json.Unmarshal(raw, &saved))
	assert.Equal(t, "mixed", saved.Replay.Online)
	assert.Equal(t, "mixed", saved.Replay.Offline)
	assert.Equal(t, "allow", saved.Replay.Web)
	assert.Greater(t, saved.Replay.OnlineUntil, time.Now().AddDate(100, 0, 0).Unix())
}

func storeRoot(t *testing.T, store offlinecache.Store) string {
	t.Helper()
	return filepath.Dir(filepath.Dir(store.BlobPath("00")))
}

// A work the user downloaded is filed under its own source and keeps playing
// from there.
func TestIPFSDownloadedWorkKeepsItsOwnCopy(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"": "x"}}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	kept, captured := "https://ipfs.io/ipfs/"+ipfsCID+"/kept.png", "https://ipfs.io/ipfs/"+ipfsCID+"/captured.png"
	require.NoError(t, store.SaveItem(&offlinecache.ItemRecord{Item: dp1playlist.PlaylistItem{Source: kept}}))
	require.NoError(t, store.SaveItem(&offlinecache.ItemRecord{Automatic: true, Item: dp1playlist.PlaylistItem{Source: captured}}))
	_, ok := m.LocalSource(kept)
	assert.False(t, ok)
	local, ok := m.LocalSource(captured)
	assert.True(t, ok, "a copy the device captured by itself from a gateway is not the user's")
	assert.Equal(t, ipfsLocal(t, captured), local)
	_, ok = m.LocalSource("https://example.org/a.png")
	assert.False(t, ok)
}

func TestIPFSWorksAreFetchedInPlayOrder(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, gate: make(chan struct{})}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	var items []dp1playlist.PlaylistItem
	for _, q := range []string{"a", "b", "c", "d", "e", "f"} {
		items = append(items, dp1playlist.PlaylistItem{Source: "ipfs://" + ipfsCID + "/?" + q})
	}
	m.Ensure(t.Context(), items, 0)
	require.Eventually(t, func() bool { return len(reader.fetched()) == 3 }, 5*time.Second, 5*time.Millisecond)
	assert.ElementsMatch(t, []string{"a", "b", "c"}, reader.fetched())

	m.Prioritize(items, 4) // the viewer jumped to e
	for i, want := range []string{"e", "f", "d"} {
		reader.gate <- struct{}{}
		require.Eventually(t, func() bool { return len(reader.fetched()) == 4+i }, 5*time.Second, 5*time.Millisecond)
		assert.Equal(t, want, reader.fetched()[3+i])
	}
	close(reader.gate)
}

// Reads still queued when the playlist changes are dropped, so the new one
// does not wait behind them.
func TestIPFSQueueFollowsThePlaylist(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, gate: make(chan struct{})}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	list := func(qs ...string) (items []dp1playlist.PlaylistItem) {
		for _, q := range qs {
			items = append(items, dp1playlist.PlaylistItem{Source: "ipfs://" + ipfsCID + "/?" + q})
		}
		return items
	}
	m.Ensure(t.Context(), list("a", "b", "c", "old1", "old2"), 0)
	require.Eventually(t, func() bool { return len(reader.fetched()) == 3 }, 5*time.Second, 5*time.Millisecond)
	m.Ensure(t.Context(), list("new"), 0)
	close(reader.gate)
	m.DrainForTest()
	assert.ElementsMatch(t, []string{"a", "b", "c", "new"}, reader.fetched())
}

func TestIPFSFailureIsTriedAgainWhileItCouldWork(t *testing.T) {
	restore := offlinecache.SetIPFSRetryDelaysForTest(20 * time.Millisecond)
	defer restore()
	for name, tc := range map[string]struct {
		err   error
		again bool
	}{
		"nobody answered":   {ipfs.ErrStalled, true},
		"the node is down":  {errors.New("connection refused"), true},
		"nothing to open":   {ipfs.ErrNotFound, false},
		"over every limit":  {ipfs.ErrTooLarge, false},
		"disk full for now": {ipfs.ErrDiskFull, true},
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := newTestStore(t)
			reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, err: tc.err}
			m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
			source := "ipfs://" + ipfsCID + "/"
			m.Ensure(t.Context(), []dp1playlist.PlaylistItem{{Source: source}}, 0)
			require.Eventually(t, func() bool { return len(reader.fetched()) > 0 }, 5*time.Second, time.Millisecond)
			reader.mu.Lock()
			reader.err = nil
			reader.mu.Unlock()
			stored := func() bool { _, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, source))); return err == nil }
			if tc.again {
				require.Eventually(t, stored, 5*time.Second, 5*time.Millisecond)
			} else {
				time.Sleep(150 * time.Millisecond)
				assert.False(t, stored())
				assert.Len(t, reader.fetched(), 1)
			}
		})
	}
}

// A full disk gives way to the work on the playlist, oldest played first, and
// only as far as it has to (PR #606 review F2).
func TestIPFSMakesRoomByDroppingOlderWorks(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "0123456789"}}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	source := func(q string) string { return "ipfs://" + ipfsCID + "/?" + q }
	has := func(q string) bool {
		_, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, source(q))))
		return err == nil
	}
	for _, q := range []string{"oldest", "older", "shown"} {
		m.Ensure(t.Context(), []dp1playlist.PlaylistItem{{Source: source(q)}}, 0)
		m.DrainForTest()
		require.True(t, has(q))
	}
	reader.full = func() error {
		if has("oldest") {
			return &ipfs.DiskFullError{Need: 10}
		}
		return nil
	}
	m.Ensure(t.Context(), []dp1playlist.PlaylistItem{{Source: source("shown")}, {Source: source("new")}}, 0)
	m.DrainForTest()
	assert.True(t, has("new"), "without waiting for a retry")
	assert.False(t, has("oldest"))
	assert.True(t, has("older"), "no more than needed")

	reader.full = func() error { return &ipfs.DiskFullError{Need: 1 << 40} }
	m.Ensure(t.Context(), []dp1playlist.PlaylistItem{{Source: source("shown")}, {Source: source("new")}, {Source: source("huge")}}, 0)
	m.DrainForTest()
	assert.True(t, has("shown") && has("new"), "the playlist's own works are never dropped")
	assert.False(t, has("huge"))
}
