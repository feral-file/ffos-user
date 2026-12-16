package dp1_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/display-protocol/dp1-go/extension/playlists"
	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// guardedDP1 builds dp1 the way main.go does: on the offline cache's
// guarded client, with real JSON and IO. debug is on so a plain-http
// dynamicQuery endpoint reaches the transport at all — that isolates the
// guard as the thing refusing it, not dp1-go's https requirement.
func guardedDP1(t *testing.T) dp1.DP1 {
	t.Helper()
	client := offlinecache.NewGuardedHTTPClient(net.DefaultResolver, 5*time.Second)
	return dp1.New(client, wrapper.NewJSON(), wrapper.NewIO(), zaptest.NewLogger(t), true, false)
}

// countingServer is a loopback server standing in for the hub on :1111: a
// test passes only if it was never reached.
func countingServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// TestDP1_GuardedClient_RefusesLoopback pins feral-file/feral-file#3623: a
// playlistUrl or a dynamicQuery endpoint on loopback is refused before any
// connection, so a playlist cannot make controld call its own hub. The
// redirect variant (public server answering 307 to loopback) is pinned by
// offlinecache's own guard tests, which can override the address policy
// for two httptest servers; this test pins that dp1 is wired to that guard.
func TestDP1_GuardedClient_RefusesLoopback(t *testing.T) {
	t.Run("playlistUrl", func(t *testing.T) {
		srv, hits := countingServer(t)
		_, _, err := guardedDP1(t).FetchPlaylist(context.Background(), srv.URL+"/playlist.json")
		require.ErrorIs(t, err, offlinecache.ErrUnsafeSource)
		assert.Zero(t, hits.Load(), "loopback server must never be dialed")
	})

	t.Run("dynamicQuery endpoint", func(t *testing.T) {
		srv, hits := countingServer(t)
		playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{
			DynamicQuery: &playlists.DynamicQuery{
				Profile:  dp1playlist.ProfileGraphQLV1,
				Endpoint: srv.URL + "/api/cast",
				Query:    `query { items(limit: {{limit}}, offset: {{offset}}) { id } }`,
				ResponseMapping: playlists.ResponseMapping{
					ItemsPath:  "data.items",
					ItemSchema: "dp1/1.0",
				},
			},
		}}
		_, err := guardedDP1(t).ProcessDynamicPlaylist(context.Background(), playlist, false)
		require.ErrorIs(t, err, offlinecache.ErrUnsafeSource)
		assert.Zero(t, hits.Load(), "loopback server must never be dialed")
	})
}

// paddedReader yields prefix, then n spaces, then suffix: JSON that is
// exactly as long as the test needs without building it in memory first.
func paddedReader(prefix string, n int64, suffix string) io.Reader {
	spaces := io.LimitReader(repeatReader(' '), n)
	return io.MultiReader(strings.NewReader(prefix), spaces, strings.NewReader(suffix))
}

type repeatReader byte

func (r repeatReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(r)
	}
	return len(p), nil
}

// TestDP1_DynamicQuery_ResponseCap pins that a dynamicQuery page is read
// at most to MaxPlaylistBodyBytes (feral-file/feral-file#3623): dp1-go
// reads it with an unbounded io.ReadAll, so an endless response would
// otherwise exhaust controld's memory. A page of exactly the cap still
// decodes, so the bound is the cap and not one byte under it.
func TestDP1_DynamicQuery_ResponseCap(t *testing.T) {
	const prefix = `{"data":{"items":[{"id":"385f79b6-a45f-4c1c-8080-e93a192adccc","title":"A","source":"https://media.example/a"}]}`
	const suffix = `}`
	fill := int64(dp1.MaxPlaylistBodyBytes - len(prefix) - len(suffix))

	tests := []struct {
		name    string
		body    func() io.Reader
		wantErr bool
	}{
		{name: "exactly the cap decodes", body: func() io.Reader { return paddedReader(prefix, fill, suffix) }},
		{name: "one byte over fails", body: func() io.Reader { return paddedReader(prefix, fill+1, suffix) }, wantErr: true},
		{name: "endless body fails", body: func() io.Reader { return io.MultiReader(strings.NewReader(prefix), repeatReader(' ')) }, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := setup(t)
			defer ts.teardown()
			ts.mockHTTP.EXPECT().Do(gomock.Any()).DoAndReturn(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(tt.body())}, nil
			})
			playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{
				DynamicQuery: &playlists.DynamicQuery{
					Profile:  dp1playlist.ProfileGraphQLV1,
					Endpoint: "https://example.com/graphql",
					Query:    `query { items(limit: {{limit}}, offset: {{offset}}) { id title source } }`,
					ResponseMapping: playlists.ResponseMapping{
						ItemsPath:  "data.items",
						ItemSchema: "dp1/1.0",
					},
				},
			}}
			result, err := ts.client.ProcessDynamicPlaylist(ts.ctx, playlist, false)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "exceeds")
				return
			}
			require.NoError(t, err)
			require.Len(t, result.Items, 1)
		})
	}
}
