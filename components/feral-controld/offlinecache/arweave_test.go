package offlinecache_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/feral-file/ffos-user/components/feral-controld/arweave"
	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
)

// arTxID is a real layer-1 transaction id (a 778-byte HTML upload; see
// arweave/testdata). It is only an identity here: the resolver is faked.
const arTxID = "wbxjJ0Efy1maLoecZbJrZ20cGcunBHsZcBUXDDtIL0Y"

type fakeArweaveResolver struct {
	body        string
	contentType string
	err         error
	calls       atomic.Int32
	lastReq     atomic.Value
}

func (r *fakeArweaveResolver) Resolve(_ context.Context, req arweave.Request) (*arweave.Work, error) {
	r.calls.Add(1)
	r.lastReq.Store(req)
	if r.err != nil {
		return nil, r.err
	}
	return &arweave.Work{TxID: req.TxID, Body: []byte(r.body), ContentType: r.contentType, ReadFrom: "https://node.example"}, nil
}

func newArweaveMaterializer(t *testing.T, store offlinecache.Store, r offlinecache.ArweaveTxResolver) *offlinecache.DeviceLocalMaterializer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cfg := offlinecache.DeviceLocalMaterializerConfig{Store: store, Logger: zaptest.NewLogger(t), Base: ctx}
	if r != nil {
		cfg.Arweave = r
	}
	m := offlinecache.NewDeviceLocalMaterializer(cfg)
	t.Cleanup(func() { cancel(); m.DrainForTest() })
	return m
}

func TestArweaveMaterializerStoresTheVerifiedWork(t *testing.T) {
	ts := setupReplay(t, offlinecache.MissPolicyFailClosed)
	defer ts.ctrl.Finish()
	a, ok := contentpath.ParseArweave("ar://" + arTxID + "?seed=7")
	require.True(t, ok)
	source := a.SourceURL()
	resolver := &fakeArweaveResolver{body: "<html>hi</html>", contentType: "text/html; charset=utf-8"}
	m := newArweaveMaterializer(t, ts.store, resolver)

	items := []dp1playlist.PlaylistItem{{ID: "a", Source: source}}
	require.Equal(t, 1, m.Ensure(context.Background(), items, 5*time.Second))

	req, _ := resolver.lastReq.Load().(arweave.Request)
	assert.Equal(t, arTxID, req.TxID, "the resolver is asked for the id and nothing else")

	rec, err := ts.store.LoadItem(offlinecache.SourceKey(source))
	require.NoError(t, err)
	assert.True(t, rec.Automatic)
	assert.True(t, rec.Coverage.Complete)
	urls := map[string]string{}
	for _, res := range rec.Resources {
		assert.Equal(t, 2, res.BrowserPolicyVersion, res.URL)
		urls[res.URL] = res.ContentType
	}
	// The entry with its query, plus this work's own origin root (one work per
	// origin, so the alias cannot collide with a sibling's).
	assert.Equal(t, map[string]string{
		a.Origin() + "/?seed=7": "text/html; charset=utf-8",
		a.Origin() + "/":        "text/html; charset=utf-8",
	}, urls)

	// A fresh record is not re-read.
	require.Equal(t, 1, m.Ensure(context.Background(), items, time.Second))
	assert.Equal(t, int32(1), resolver.calls.Load())
}

func TestArweaveMaterializerFailuresLeaveNoRecord(t *testing.T) {
	ts := setupReplay(t, offlinecache.MissPolicyFailClosed)
	defer ts.ctrl.Finish()
	a, _ := contentpath.ParseArweave("ar://" + arTxID)
	source := a.SourceURL()
	items := []dp1playlist.PlaylistItem{{ID: "a", Source: source}}

	m := newArweaveMaterializer(t, ts.store, &fakeArweaveResolver{err: arweave.ErrBadProof})
	assert.Equal(t, 0, m.Ensure(context.Background(), items, 5*time.Second))
	_, err := ts.store.LoadItem(offlinecache.SourceKey(source))
	assert.ErrorIs(t, err, offlinecache.ErrItemNotFound, "bytes that failed verification are never stored")

	// A disabled reader (no resolver) leaves the work unplayable, not broken.
	m = newArweaveMaterializer(t, ts.store, nil)
	assert.Equal(t, 0, m.Ensure(context.Background(), items, 5*time.Second))
}
