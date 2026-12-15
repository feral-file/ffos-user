package offlinecache_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// FF_REPLAY_FIXTURES points the native contract tests at actual Go store output.
func TestReplayManifest(t *testing.T) {
	root := os.Getenv("FF_REPLAY_FIXTURES")
	if root == "" {
		root = t.TempDir()
	}
	store := offlinecache.NewStore(root, wrapper.NewOS(), wrapper.NewJSON(), zaptest.NewLogger(t))
	hash := writeBlobString(t, store, "<html>offline</html>")
	files, err := os.OpenRoot(root)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, files.Close()) })
	const future = 4102444800
	for _, tc := range []struct {
		name                 string
		automatic, fallback  bool
		version              int
		expiry               int64
		online, offline, web string
	}{
		{"keep", false, false, 2, 0, "isolated", "isolated", "allow"},
		{"fallback", true, true, 2, 0, "live", "mixed", "allow"},
		{"fresh", true, false, 2, future, "mixed", "mixed", "allow"},
		{"expired", true, false, 2, 1, "mixed", "mixed", "allow"},
		{"legacy", false, false, 1, 0, "isolated", "isolated", "needsRecapture"},
		{"unknown", false, false, 3, 0, "isolated", "isolated", "reject"},
		{"automatic-legacy", true, false, 0, 0, "mixed", "mixed", "live"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := sourceFor(tc.name)
			entry := offlinecache.Resource{URL: source, Status: 200, SHA256: hash, ContentType: "text/html", BrowserPolicyVersion: tc.version}
			if tc.expiry != 0 {
				entry.FreshUntil = time.Unix(tc.expiry, 0).UTC()
			}
			rec := &offlinecache.ItemRecord{
				Automatic: tc.automatic, OfflineFallback: tc.fallback, Item: dp1playlist.PlaylistItem{ID: tc.name, Source: source},
				Entry: source, Resources: []offlinecache.Resource{entry}, Coverage: offlinecache.Coverage{Complete: true},
			}
			require.NoError(t, store.SaveItem(rec))
			key := offlinecache.SourceKey(source)
			raw, err := files.ReadFile(filepath.Join("items", key+".json"))
			require.NoError(t, err)
			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(raw, &fields))
			want, err := json.Marshal(map[string]any{"online": tc.online, "offline": tc.offline, "web": tc.web, "onlineUntil": tc.expiry})
			require.NoError(t, err)
			require.JSONEq(t, string(want), string(fields["replayV1"]))
			if tc.automatic {
				require.Contains(t, fields, "record")
				require.NotContains(t, fields, "item")
			} else {
				require.Contains(t, fields, "item")
			}
			loaded, err := store.LoadItem(key)
			require.NoError(t, err)
			require.Equal(t, rec, loaded)
		})
	}
}
