package offlinecache_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

func TestCaptureObserved_NoHeadlessBrowser_OfflineFallbackSurvivesNoCache(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/index.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte("<!doctype html><script src=\"/sketch.js\"></script>"))
	})
	mux.HandleFunc("/sketch.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte("console.log('art');"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := offlinecache.NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
	httpClient := wrapper.NewHTTPClient()
	// Downloader is nil: proves CaptureObserved never spawns a headless browser.
	cap := offlinecache.NewCapturer(
		nil,
		nil,
		httpClient,
		httpClient,
		publicResolver{},
		store,
		wrapper.NewJSON(),
		wrapper.NewIO(),
		wrapper.NewClock(),
		0,
		zap.NewNop(),
	)

	item := dp1playlist.PlaylistItem{Source: srv.URL + "/index.html"}
	observed := []offlinecache.ObservedResource{
		{URL: srv.URL + "/index.html", Method: "GET", Status: 200, MimeType: "text/html"},
		{URL: srv.URL + "/sketch.js", Method: "GET", Status: 200, MimeType: "application/javascript"},
	}

	svc := offlinecache.NewService(store, nil, cap, nil, wrapper.NewJSON(), 0, 0, nil, offlinecache.AdmissionOptions{}, zap.NewNop())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, svc.Start(ctx))
	defer svc.Stop()

	type liveObserver interface {
		ObserveLiveSoftware(string, []offlinecache.ObservedResource)
	}
	svc.(liveObserver).ObserveLiveSoftware(item.Source, observed)

	require.Eventually(t, func() bool {
		return svc.HasReplayableItem(item.Source)
	}, 5*time.Second, 25*time.Millisecond, "live-observed software work should become replayable offline")

	rec, err := store.LoadItem(offlinecache.SourceKey(item.Source))
	require.NoError(t, err)
	assert.True(t, rec.Automatic)
	assert.True(t, rec.OfflineFallback)
	assert.True(t, rec.Coverage.Complete)
	require.Len(t, rec.Resources, 2)
	for _, r := range rec.Resources {
		assert.Equal(t, 2, r.BrowserPolicyVersion)
		assert.NotEmpty(t, r.SHA256)
	}

	// Hidden from manual Downloads status (hideAutomatic=true).
	st, err := svc.Status(offlinecache.StatusRequest{Sources: []string{item.Source}})
	require.NoError(t, err)
	require.Len(t, st.Items, 1)
	assert.Equal(t, offlinecache.StateNotCached, st.Items[0].State)
}
