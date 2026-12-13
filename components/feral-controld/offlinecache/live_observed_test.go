package offlinecache_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

type controllableClock struct {
	wrapper.Clock
	mu  sync.Mutex
	now time.Time
}

func (c *controllableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *controllableClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *controllableClock) Since(t time.Time) time.Duration { return c.Now().Sub(t) }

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
		ObserveLiveSoftware(string, string, []offlinecache.ObservedResource) bool
	}
	assert.True(t, svc.(liveObserver).ObserveLiveSoftware(item.Source, item.Source, observed))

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

func TestCaptureObserved_PreservesCORSHeadersOnPreflightsAndRedirects(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/target.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Access-Control-Allow-Origin", "https://art.example")
		_, _ = w.Write([]byte("export const x = 1;"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := offlinecache.NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
	httpClient := wrapper.NewHTTPClient()
	cap := offlinecache.NewCapturer(
		nil, nil, httpClient, httpClient, publicResolver{}, store,
		wrapper.NewJSON(), wrapper.NewIO(), wrapper.NewClock(), 0, zap.NewNop(),
	)

	item := dp1playlist.PlaylistItem{Source: srv.URL + "/redirect.js"}
	withHeaders := []offlinecache.ObservedResource{
		{
			URL:    srv.URL + "/target.js",
			Method: "OPTIONS",
			Status: 204,
			Headers: map[string]string{
				"Access-Control-Allow-Origin":  "https://art.example",
				"Access-Control-Allow-Methods": "GET, OPTIONS",
			},
		},
		{
			URL:        srv.URL + "/redirect.js",
			Method:     "GET",
			Status:     302,
			RedirectTo: srv.URL + "/target.js",
			Headers: map[string]string{
				"Location":                    srv.URL + "/target.js",
				"Access-Control-Allow-Origin": "https://art.example",
			},
		},
		{
			URL:      srv.URL + "/target.js",
			Method:   "GET",
			Status:   200,
			MimeType: "application/javascript",
			Headers: map[string]string{
				"Content-Type":                "application/javascript",
				"Access-Control-Allow-Origin": "https://art.example",
			},
		},
	}

	rec, err := cap.(offlinecache.ObservedCapturer).CaptureObserved(context.Background(), item, srv.URL+"/target.js", withHeaders)
	require.NoError(t, err)
	assert.True(t, rec.Coverage.Complete, "expected complete capture with replay headers, got: %s", rec.Coverage.Reason)
	require.Len(t, rec.Resources, 3)

	preflight := rec.Resources[0]
	assert.Equal(t, "OPTIONS", preflight.Method)
	assert.Equal(t, 2, preflight.BrowserPolicyVersion)
	assert.Equal(t, "https://art.example", preflight.Headers["Access-Control-Allow-Origin"])
	assert.Contains(t, preflight.HeaderFields, offlinecache.HeaderField{Name: "Access-Control-Allow-Origin", Value: "https://art.example"})

	redir := rec.Resources[1]
	assert.Equal(t, 302, redir.Status)
	assert.Equal(t, 2, redir.BrowserPolicyVersion)
	assert.Equal(t, "https://art.example", redir.Headers["Access-Control-Allow-Origin"])
	assert.Contains(t, redir.HeaderFields, offlinecache.HeaderField{Name: "Location", Value: srv.URL + "/target.js"})
	assert.Contains(t, redir.HeaderFields, offlinecache.HeaderField{Name: "Access-Control-Allow-Origin", Value: "https://art.example"})

	// Headerless preflight/redirect must NOT be marked BrowserPolicyVersion 2 or Complete.
	headerless := []offlinecache.ObservedResource{
		{URL: srv.URL + "/target.js", Method: "OPTIONS", Status: 204},
		{URL: srv.URL + "/redirect.js", Method: "GET", Status: 302, RedirectTo: srv.URL + "/target.js"},
	}
	incompleteRec, err := cap.(offlinecache.ObservedCapturer).CaptureObserved(context.Background(), item, srv.URL+"/target.js", headerless)
	require.NoError(t, err)
	assert.False(t, incompleteRec.Coverage.Complete)
	for _, r := range incompleteRec.Resources {
		assert.Zero(t, r.BrowserPolicyVersion)
	}
}

func TestObserveLiveSoftware_RetriesPartialCaptureWithBackoffAndBeforeStartReturnsFalse(t *testing.T) {
	var scriptFail atomic.Bool
	scriptFail.Store(true)
	var scriptCalls atomic.Int32

	mux := http.NewServeMux()
	mux.HandleFunc("/index.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><script src=\"/sketch.js\"></script>"))
	})
	mux.HandleFunc("/sketch.js", func(w http.ResponseWriter, r *http.Request) {
		scriptCalls.Add(1)
		if scriptFail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte("console.log('ok');"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	clk := &controllableClock{Clock: wrapper.NewClock(), now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	store := offlinecache.NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
	httpClient := wrapper.NewHTTPClient()
	cap := offlinecache.NewCapturer(
		nil, nil, httpClient, httpClient, publicResolver{}, store,
		wrapper.NewJSON(), wrapper.NewIO(), clk, 0, zap.NewNop(),
	)
	svc := offlinecache.NewService(
		store, nil, cap, nil, wrapper.NewJSON(), 0, 0, nil,
		offlinecache.AdmissionOptions{Clock: clk}, zap.NewNop(),
	)

	type liveObserver interface {
		ObserveLiveSoftware(string, string, []offlinecache.ObservedResource) bool
	}
	obs := svc.(liveObserver)
	item := dp1playlist.PlaylistItem{Source: srv.URL + "/index.html"}
	observed := []offlinecache.ObservedResource{
		{URL: srv.URL + "/index.html", Method: "GET", Status: 200, Headers: map[string]string{"Content-Type": "text/html"}},
		{URL: srv.URL + "/sketch.js", Method: "GET", Status: 200, Headers: map[string]string{"Content-Type": "application/javascript"}},
	}

	// Before Start, ObserveLiveSoftware must return false so the watcher keeps the occurrence.
	assert.False(t, obs.ObserveLiveSoftware(item.Source, item.Source, observed))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, svc.Start(ctx))
	defer svc.Stop()

	// First observation saves a partial fallback because /sketch.js returns 503.
	assert.True(t, obs.ObserveLiveSoftware(item.Source, item.Source, observed))
	require.Eventually(t, func() bool {
		rec, err := store.LoadItem(offlinecache.SourceKey(item.Source))
		return err == nil && !rec.Coverage.Complete
	}, 5*time.Second, 25*time.Millisecond)
	assert.False(t, svc.HasReplayableItem(item.Source))

	// Origin recovers; immediate retry is gated by backoff.
	scriptFail.Store(false)
	callsBefore := scriptCalls.Load()
	assert.True(t, obs.ObserveLiveSoftware(item.Source, item.Source, observed))
	time.Sleep(150 * time.Millisecond)
	assert.Equal(t, callsBefore, scriptCalls.Load(), "immediate retry should wait out backoff")

	// Advance clock past backoff; next observation repairs the partial record.
	clk.Advance(time.Minute)
	assert.True(t, obs.ObserveLiveSoftware(item.Source, item.Source, observed))
	require.Eventually(t, func() bool {
		return svc.HasReplayableItem(item.Source)
	}, 5*time.Second, 25*time.Millisecond, "partial fallback should repair once origin recovers past backoff")

	rec, err := store.LoadItem(offlinecache.SourceKey(item.Source))
	require.NoError(t, err)
	assert.True(t, rec.Coverage.Complete)
}

func TestObserveLiveSoftware_RefreshesOnDependencyChangeAndHonorsClearAndPromotion(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/art", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>art"))
	})
	mux.HandleFunc("/v1.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte("v1"))
	})
	mux.HandleFunc("/v2.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte("v2"))
	})
	mux.HandleFunc("/art-b", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>art-b"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	clk := &controllableClock{Clock: wrapper.NewClock(), now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	store := offlinecache.NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
	httpClient := wrapper.NewHTTPClient()
	cap := offlinecache.NewCapturer(
		nil, nil, httpClient, httpClient, publicResolver{}, store,
		wrapper.NewJSON(), wrapper.NewIO(), clk, 0, zap.NewNop(),
	)

	// Gate admission so we can also test queuing A then B and promoting A.
	var allowAdmit atomic.Bool
	allowAdmit.Store(true)
	gate := &toggleAdmission{allow: &allowAdmit}
	svc := offlinecache.NewService(
		store, &fixedClassifier{class: offlinecache.ClassSoftware}, cap, nil, wrapper.NewJSON(), 0, 0, nil,
		offlinecache.AdmissionOptions{Controller: gate, Clock: clk, RetryInterval: 10 * time.Millisecond}, zap.NewNop(),
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, svc.Start(ctx))
	defer svc.Stop()

	type liveObserver interface {
		ObserveLiveSoftware(string, string, []offlinecache.ObservedResource) bool
	}
	obs := svc.(liveObserver)
	srcA := srv.URL + "/art"
	srcB := srv.URL + "/art-b"

	// F4: capture v1, then observe v2 dependency change -> fallback refreshes to v2.
	v1Obs := []offlinecache.ObservedResource{
		{URL: srcA, Method: "GET", Status: 200, Headers: map[string]string{"Content-Type": "text/html"}},
		{URL: srv.URL + "/v1.js", Method: "GET", Status: 200, Headers: map[string]string{"Content-Type": "application/javascript"}},
	}
	v2Obs := []offlinecache.ObservedResource{
		{URL: srcA, Method: "GET", Status: 200, Headers: map[string]string{"Content-Type": "text/html"}},
		{URL: srv.URL + "/v2.js", Method: "GET", Status: 200, Headers: map[string]string{"Content-Type": "application/javascript"}},
	}
	assert.True(t, obs.ObserveLiveSoftware(srcA, srcA, v1Obs))
	require.Eventually(t, func() bool {
		rec, err := store.LoadItem(offlinecache.SourceKey(srcA))
		if err != nil {
			return false
		}
		_, ok := rec.ResourceByURL(srv.URL + "/v1.js")
		return ok
	}, 5*time.Second, 20*time.Millisecond)

	assert.True(t, obs.ObserveLiveSoftware(srcA, srcA, v2Obs))
	require.Eventually(t, func() bool {
		rec, err := store.LoadItem(offlinecache.SourceKey(srcA))
		if err != nil {
			return false
		}
		_, ok := rec.ResourceByURL(srv.URL + "/v2.js")
		return ok
	}, 5*time.Second, 20*time.Millisecond, "dependency change should refresh automatic fallback")

	// F5: explicit ClearItem suppresses repopulation for that source.
	require.NoError(t, svc.ClearItem(srcA))
	assert.True(t, obs.ObserveLiveSoftware(srcA, srcA, v2Obs))
	time.Sleep(150 * time.Millisecond)
	assert.False(t, svc.HasReplayableItem(srcA), "cleared item must not be repopulated by live observation")

	// F6: queue A then B while admission holds; explicit DownloadItem(A) must promote A.
	allowAdmit.Store(false)
	mux.HandleFunc("/art-fresh", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>fresh"))
	})
	freshA := srv.URL + "/art-fresh"
	assert.True(t, obs.ObserveLiveSoftware(freshA, freshA, []offlinecache.ObservedResource{
		{URL: freshA, Method: "GET", Status: 200, Headers: map[string]string{"Content-Type": "text/html"}},
	}))
	assert.True(t, obs.ObserveLiveSoftware(srcB, srcB, []offlinecache.ObservedResource{
		{URL: srcB, Method: "GET", Status: 200, Headers: map[string]string{"Content-Type": "text/html"}},
	}))
	require.NoError(t, svc.DownloadItem(ctx, dp1playlist.PlaylistItem{Source: freshA}))
	allowAdmit.Store(true)

	require.Eventually(t, func() bool {
		rec, err := store.LoadItem(offlinecache.SourceKey(freshA))
		return err == nil && !rec.Automatic && !rec.OfflineFallback
	}, 5*time.Second, 20*time.Millisecond, "explicit DownloadItem must promote queued automatic job even after another automatic job queued")

	st, err := svc.Status(offlinecache.StatusRequest{Sources: []string{freshA}})
	require.NoError(t, err)
	require.Len(t, st.Items, 1)
	assert.Equal(t, offlinecache.StateReady, st.Items[0].State)
}

type fixedClassifier struct {
	class offlinecache.MediaClass
}

func (c *fixedClassifier) Classify(context.Context, string) (offlinecache.MediaClass, error) {
	return c.class, nil
}

type toggleAdmission struct {
	allow *atomic.Bool
}

func (g *toggleAdmission) Admit(offlinecache.MediaClass) offlinecache.AdmissionDecision {
	if g.allow.Load() {
		return offlinecache.AdmissionDecision{Allowed: true}
	}
	return offlinecache.AdmissionDecision{Allowed: false, Reason: "test_hold"}
}

func TestObserveLiveSoftware_PreservesWorkingFallbackWhenRefreshFails(t *testing.T) {
	var scriptFail atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/art", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><script src=\"/sketch.js\"></script>"))
	})
	mux.HandleFunc("/sketch.js", func(w http.ResponseWriter, r *http.Request) {
		if scriptFail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte("console.log('healthy');"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	clk := &controllableClock{Clock: wrapper.NewClock(), now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	store := offlinecache.NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
	httpClient := wrapper.NewHTTPClient()
	cap := offlinecache.NewCapturer(
		nil, nil, httpClient, httpClient, publicResolver{}, store,
		wrapper.NewJSON(), wrapper.NewIO(), clk, 0, zap.NewNop(),
	)
	svc := offlinecache.NewService(
		store, nil, cap, nil, wrapper.NewJSON(), 0, 0, nil,
		offlinecache.AdmissionOptions{Clock: clk}, zap.NewNop(),
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, svc.Start(ctx))
	defer svc.Stop()

	type liveObserver interface {
		ObserveLiveSoftware(string, string, []offlinecache.ObservedResource) bool
	}
	obs := svc.(liveObserver)
	src := srv.URL + "/art"
	observed := []offlinecache.ObservedResource{
		{URL: src, Method: "GET", Status: 200, Headers: map[string]string{"Content-Type": "text/html"}},
		{URL: srv.URL + "/sketch.js", Method: "GET", Status: 200, Headers: map[string]string{"Content-Type": "application/javascript"}},
	}

	assert.True(t, obs.ObserveLiveSoftware(src, src, observed))
	require.Eventually(t, func() bool {
		return svc.HasReplayableItem(src)
	}, 5*time.Second, 20*time.Millisecond)

	// Advance past the 24h refresh window and fail /sketch.js with 503.
	clk.Advance(25 * time.Hour)
	scriptFail.Store(true)
	assert.True(t, obs.ObserveLiveSoftware(src, src, observed))
	time.Sleep(200 * time.Millisecond)

	// The previously complete fallback must remain intact and replayable.
	assert.True(t, svc.HasReplayableItem(src), "failed refresh must preserve existing complete fallback")
	rec, err := store.LoadItem(offlinecache.SourceKey(src))
	require.NoError(t, err)
	assert.True(t, rec.Coverage.Complete)
	scriptRes, ok := rec.ResourceByURL(srv.URL + "/sketch.js")
	require.True(t, ok)
	assert.NotEmpty(t, scriptRes.SHA256)
}

func TestCaptureObserved_FragmentAndNormalizedEntryReplayReady(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/index.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><script src=\"/sketch.js\"></script>"))
	})
	mux.HandleFunc("/sketch.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte("console.log('ok');"))
	})
	mux.HandleFunc("/cid/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html>ipfs"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := offlinecache.NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
	httpClient := wrapper.NewHTTPClient()
	cap := offlinecache.NewCapturer(
		nil, nil, httpClient, httpClient, publicResolver{}, store,
		wrapper.NewJSON(), wrapper.NewIO(), wrapper.NewClock(), 0, zap.NewNop(),
	)
	replay := offlinecache.NewNativePlaybackCache(store)
	ctx := context.Background()

	// Case 1: source URL carries a #fragment that Chromium strips from HTTP requests.
	fragSource := srv.URL + "/index.html#edition=1"
	fragEntry := srv.URL + "/index.html"
	fragRec, err := cap.(offlinecache.ObservedCapturer).CaptureObserved(ctx, dp1playlist.PlaylistItem{Source: fragSource}, fragEntry, []offlinecache.ObservedResource{
		{URL: fragEntry, Method: "GET", Status: 200, MimeType: "text/html"},
		{URL: srv.URL + "/sketch.js", Method: "GET", Status: 200, MimeType: "application/javascript"},
	})
	require.NoError(t, err)
	assert.True(t, fragRec.Coverage.Complete)
	assert.Equal(t, fragEntry, fragRec.Entry)
	count, err := replay.SyncPlaylist(ctx, []string{fragSource})
	require.NoError(t, err)
	assert.Equal(t, 1, count, "fragment source should be replayable via normalized Entry")

	// Case 2: source URL is a bare path normalized to trailing slash without an observed 3xx.
	bareSource := srv.URL + "/cid?fxhash=abc"
	slashEntry := srv.URL + "/cid/?fxhash=abc"
	cidRec, err := cap.(offlinecache.ObservedCapturer).CaptureObserved(ctx, dp1playlist.PlaylistItem{Source: bareSource}, slashEntry, []offlinecache.ObservedResource{
		{URL: slashEntry, Method: "GET", Status: 200, MimeType: "text/html"},
	})
	require.NoError(t, err)
	assert.True(t, cidRec.Coverage.Complete)
	assert.Equal(t, slashEntry, cidRec.Entry)
	alias, ok := cidRec.ResourceByURL(bareSource)
	require.True(t, ok, "normalized source should retain a redirect alias to the observed entry")
	assert.Equal(t, http.StatusFound, alias.Status)
	assert.Equal(t, slashEntry, alias.RedirectTo)
	assert.Equal(t, 2, alias.BrowserPolicyVersion)
	count, err = replay.SyncPlaylist(ctx, []string{bareSource})
	require.NoError(t, err)
	assert.Equal(t, 1, count, "normalized bare-path source should be replayable")
}

func TestObserveLiveSoftware_DoesNotDowngradeCompletedExplicitKeep(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/art", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>art"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	clk := &controllableClock{Clock: wrapper.NewClock(), now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	store := offlinecache.NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
	httpClient := wrapper.NewHTTPClient()
	cap := offlinecache.NewCapturer(
		nil, nil, httpClient, httpClient, publicResolver{}, store,
		wrapper.NewJSON(), wrapper.NewIO(), clk, 0, zap.NewNop(),
	)

	var allowAdmit atomic.Bool
	allowAdmit.Store(false)
	gate := &toggleAdmission{allow: &allowAdmit}
	svc := offlinecache.NewService(
		store, &fixedClassifier{class: offlinecache.ClassSoftware}, cap, nil, wrapper.NewJSON(), 0, 0, nil,
		offlinecache.AdmissionOptions{Controller: gate, Clock: clk, RetryInterval: 10 * time.Millisecond}, zap.NewNop(),
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, svc.Start(ctx))
	defer svc.Stop()

	type liveObserver interface {
		ObserveLiveSoftware(string, string, []offlinecache.ObservedResource) bool
	}
	src := srv.URL + "/art"
	obs := []offlinecache.ObservedResource{
		{URL: src, Method: "GET", Status: 200, Headers: map[string]string{"Content-Type": "text/html"}},
	}

	// Queue an automatic live observation while admission is held.
	assert.True(t, svc.(liveObserver).ObserveLiveSoftware(src, src, obs))

	// Persist an explicit Keep record before the automatic job runs (simulating a
	// completed explicit Keep racing with an already-queued automatic observation).
	keepRec := &offlinecache.ItemRecord{
		Automatic:       false,
		OfflineFallback: false,
		Item:            dp1playlist.PlaylistItem{Source: src},
		Entry:           src,
		Resources: []offlinecache.Resource{{
			URL:                  src,
			Status:               http.StatusOK,
			ContentType:          "text/html",
			BrowserPolicyVersion: 2,
			HeaderFields:         []offlinecache.HeaderField{{Name: "Content-Type", Value: "text/html"}},
		}},
		Coverage:   offlinecache.Coverage{Complete: true},
		CapturedAt: clk.Now().UTC(),
	}
	require.NoError(t, store.SaveItem(keepRec))

	// Release admission so the queued automatic job executes.
	allowAdmit.Store(true)
	time.Sleep(150 * time.Millisecond)

	got, err := store.LoadItem(offlinecache.SourceKey(src))
	require.NoError(t, err)
	assert.False(t, got.Automatic, "queued automatic observation must not downgrade explicit Keep")
	assert.False(t, got.OfflineFallback, "queued automatic observation must not mark explicit Keep as offlineFallback")

	st, err := svc.Status(offlinecache.StatusRequest{Sources: []string{src}})
	require.NoError(t, err)
	require.Len(t, st.Items, 1)
	assert.Equal(t, offlinecache.StateReady, st.Items[0].State)
}

type stubLiveSoftwareObserver struct {
	mu      sync.Mutex
	calls   []liveObserverCall
	finish  int
	handler func(ctx context.Context, item dp1playlist.PlaylistItem, current, total int) (string, []offlinecache.ObservedResource, error)
}

type liveObserverCall struct {
	source  string
	current int
	total   int
}

func (s *stubLiveSoftwareObserver) ObserveSoftwareItem(ctx context.Context, item dp1playlist.PlaylistItem, current, total int) (string, []offlinecache.ObservedResource, error) {
	s.mu.Lock()
	s.calls = append(s.calls, liveObserverCall{source: item.Source, current: current, total: total})
	fn := s.handler
	s.mu.Unlock()
	return fn(ctx, item, current, total)
}

func (s *stubLiveSoftwareObserver) FinishBatch(context.Context) {
	s.mu.Lock()
	s.finish++
	s.mu.Unlock()
}

type softwareDeniedAdmission struct{}

func (softwareDeniedAdmission) Admit(c offlinecache.MediaClass) offlinecache.AdmissionDecision {
	if c == offlinecache.ClassSoftware {
		return offlinecache.AdmissionDecision{Allowed: false, Reason: "software_thermal_block"}
	}
	return offlinecache.AdmissionDecision{Allowed: true}
}

func TestLiveSoftwareObserver_PromotesExistingFallbackAndCyclesUncachedBatch(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/a.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>a"))
	})
	mux.HandleFunc("/b.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>b"))
	})
	mux.HandleFunc("/c.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>c"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := offlinecache.NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
	httpClient := wrapper.NewHTTPClient()
	// Nil downloader proves no headless SwiftShader browser is ever launched.
	cap := offlinecache.NewCapturer(
		nil, nil, httpClient, httpClient, publicResolver{}, store,
		wrapper.NewJSON(), wrapper.NewIO(), wrapper.NewClock(), 0, zap.NewNop(),
	)
	// Admission denies ClassSoftware (simulating old 75C SwiftShader gate) but allows ClassMedia.
	svc := offlinecache.NewService(
		store, &fixedClassifier{class: offlinecache.ClassSoftware}, cap, nil, wrapper.NewJSON(), 0, 0, nil,
		offlinecache.AdmissionOptions{Controller: softwareDeniedAdmission{}, RetryInterval: 10 * time.Millisecond}, zap.NewNop(),
	)
	type liveConfigurable interface {
		ObserveLiveSoftware(string, string, []offlinecache.ObservedResource) bool
		SetLiveSoftwareObserver(offlinecache.LiveSoftwareObserver)
		SetDisallowHeadless(bool)
	}
	cfg := svc.(liveConfigurable)
	stub := &stubLiveSoftwareObserver{
		handler: func(_ context.Context, item dp1playlist.PlaylistItem, _, _ int) (string, []offlinecache.ObservedResource, error) {
			return item.Source, []offlinecache.ObservedResource{
				{URL: item.Source, Method: "GET", Status: 200, MimeType: "text/html"},
			}, nil
		},
	}
	cfg.SetLiveSoftwareObserver(stub)
	cfg.SetDisallowHeadless(true)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, svc.Start(ctx))
	defer svc.Stop()

	srcA := srv.URL + "/a.html"
	srcB := srv.URL + "/b.html"
	srcC := srv.URL + "/c.html"

	// 1) Pre-populate A as a complete automatic OfflineFallback, then Keep A -> promotes in place with 0 liveObserver calls.
	assert.True(t, cfg.ObserveLiveSoftware(srcA, srcA, []offlinecache.ObservedResource{
		{URL: srcA, Method: "GET", Status: 200, MimeType: "text/html"},
	}))
	require.Eventually(t, func() bool {
		return svc.HasReplayableItem(srcA)
	}, 5*time.Second, 20*time.Millisecond)

	require.NoError(t, svc.DownloadItem(ctx, dp1playlist.PlaylistItem{Source: srcA}))
	require.Eventually(t, func() bool {
		rec, err := store.LoadItem(offlinecache.SourceKey(srcA))
		return err == nil && !rec.Automatic && !rec.OfflineFallback
	}, 5*time.Second, 20*time.Millisecond)
	stub.mu.Lock()
	assert.Empty(t, stub.calls, "promoting an already-complete live fallback must not interrupt display")
	stub.mu.Unlock()

	// 2) Keep uncached B and C -> cycles through liveObserver (even with softwareDeniedAdmission) and calls FinishBatch.
	require.NoError(t, svc.DownloadItem(ctx, dp1playlist.PlaylistItem{Source: srcB}))
	require.NoError(t, svc.DownloadItem(ctx, dp1playlist.PlaylistItem{Source: srcC}))
	require.Eventually(t, func() bool {
		recB, errB := store.LoadItem(offlinecache.SourceKey(srcB))
		recC, errC := store.LoadItem(offlinecache.SourceKey(srcC))
		return errB == nil && !recB.Automatic && errC == nil && !recC.Automatic
	}, 5*time.Second, 20*time.Millisecond)
	require.Eventually(t, func() bool {
		stub.mu.Lock()
		defer stub.mu.Unlock()
		return stub.finish >= 1
	}, 5*time.Second, 20*time.Millisecond)

	stub.mu.Lock()
	require.Len(t, stub.calls, 2)
	assert.Equal(t, srcB, stub.calls[0].source)
	assert.Equal(t, srcC, stub.calls[1].source)
	stub.mu.Unlock()
}

func TestLiveSoftwareObserver_PreemptionAbortsRemainingQueuedSoftwareJobs(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/p1.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>p1"))
	})
	mux.HandleFunc("/p2.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>p2"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := offlinecache.NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
	httpClient := wrapper.NewHTTPClient()
	cap := offlinecache.NewCapturer(
		nil, nil, httpClient, httpClient, publicResolver{}, store,
		wrapper.NewJSON(), wrapper.NewIO(), wrapper.NewClock(), 0, zap.NewNop(),
	)
	svc := offlinecache.NewService(
		store, &fixedClassifier{class: offlinecache.ClassSoftware}, cap, nil, wrapper.NewJSON(), 0, 0, nil,
		offlinecache.AdmissionOptions{}, zap.NewNop(),
	)
	type liveConfigurable interface {
		SetLiveSoftwareObserver(offlinecache.LiveSoftwareObserver)
		SetDisallowHeadless(bool)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	stub := &stubLiveSoftwareObserver{
		handler: func(_ context.Context, _ dp1playlist.PlaylistItem, _, _ int) (string, []offlinecache.ObservedResource, error) {
			close(started)
			<-release
			return "", nil, offlinecache.ErrLiveCapturePreempted
		},
	}
	svc.(liveConfigurable).SetLiveSoftwareObserver(stub)
	svc.(liveConfigurable).SetDisallowHeadless(true)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, svc.Start(ctx))
	defer svc.Stop()

	src1 := srv.URL + "/p1.html"
	src2 := srv.URL + "/p2.html"
	require.NoError(t, svc.DownloadItem(ctx, dp1playlist.PlaylistItem{Source: src1}))
	<-started
	// Queue p2 while p1 is running, then preempt p1.
	require.NoError(t, svc.DownloadItem(ctx, dp1playlist.PlaylistItem{Source: src2}))
	close(release)

	require.Eventually(t, func() bool {
		st, err := svc.Status(offlinecache.StatusRequest{Sources: []string{src1, src2}})
		return err == nil && len(st.Items) == 2 &&
			st.Items[0].State == offlinecache.StateFailed &&
			st.Items[1].State == offlinecache.StateFailed
	}, 5*time.Second, 20*time.Millisecond)

	stub.mu.Lock()
	assert.Len(t, stub.calls, 1, "preempted batch must not invoke liveObserver for remaining queued software jobs")
	stub.mu.Unlock()
}

func TestLiveSoftwareObserver_FencesSubsequentItemsWhenPreemptedDuringHTTPDownload(t *testing.T) {
	aFetchStarted := make(chan struct{})
	aFetchRelease := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/a.html", func(w http.ResponseWriter, r *http.Request) {
		close(aFetchStarted)
		<-aFetchRelease
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>a"))
	})
	mux.HandleFunc("/b.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>b"))
	})
	mux.HandleFunc("/c.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>c"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := offlinecache.NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
	httpClient := wrapper.NewHTTPClient()
	cap := offlinecache.NewCapturer(
		nil, nil, httpClient, httpClient, publicResolver{}, store,
		wrapper.NewJSON(), wrapper.NewIO(), wrapper.NewClock(), 0, zap.NewNop(),
	)
	svc := offlinecache.NewService(
		store, &fixedClassifier{class: offlinecache.ClassSoftware}, cap, nil, wrapper.NewJSON(), 0, 0, nil,
		offlinecache.AdmissionOptions{}, zap.NewNop(),
	)
	type liveConfigurable interface {
		SetLiveSoftwareObserver(offlinecache.LiveSoftwareObserver)
		SetDisallowHeadless(bool)
	}
	var preempted atomic.Bool
	stub := &stubLiveSoftwareObserver{
		handler: func(_ context.Context, item dp1playlist.PlaylistItem, current, _ int) (string, []offlinecache.ObservedResource, error) {
			if current > 1 && preempted.Load() {
				// Matches host afterOccurrence fence returning capture_preempted.
				return "", nil, offlinecache.ErrLiveCapturePreempted
			}
			return item.Source, []offlinecache.ObservedResource{
				{URL: item.Source, Method: "GET", Status: 200, MimeType: "text/html"},
			}, nil
		},
	}
	svc.(liveConfigurable).SetLiveSoftwareObserver(stub)
	svc.(liveConfigurable).SetDisallowHeadless(true)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, svc.Start(ctx))
	defer svc.Stop()

	srcA := srv.URL + "/a.html"
	srcB := srv.URL + "/b.html"
	srcC := srv.URL + "/c.html"
	require.NoError(t, svc.DownloadItem(ctx, dp1playlist.PlaylistItem{Source: srcA}))
	<-aFetchStarted
	// Queue B and C while A's HTTP transfer is in flight, then owner preempts.
	require.NoError(t, svc.DownloadItem(ctx, dp1playlist.PlaylistItem{Source: srcB}))
	require.NoError(t, svc.DownloadItem(ctx, dp1playlist.PlaylistItem{Source: srcC}))
	preempted.Store(true)
	close(aFetchRelease)

	require.Eventually(t, func() bool {
		st, err := svc.Status(offlinecache.StatusRequest{Sources: []string{srcA, srcB, srcC}})
		if err != nil || len(st.Items) != 3 {
			return false
		}
		bySource := make(map[string]offlinecache.ItemState, len(st.Items))
		for _, item := range st.Items {
			bySource[item.Source] = item.State
		}
		return bySource[srcA] == offlinecache.StateReady &&
			bySource[srcB] == offlinecache.StateFailed &&
			bySource[srcC] == offlinecache.StateFailed
	}, 5*time.Second, 20*time.Millisecond)

	stub.mu.Lock()
	assert.Len(t, stub.calls, 2, "C must be aborted immediately once B hits the preemption fence")
	stub.mu.Unlock()
}

func TestLiveSoftwareObserver_FinishesBatchWhenLastDeferredItemCleared(t *testing.T) {
	aFetchStarted := make(chan struct{})
	aFetchRelease := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/a.html", func(w http.ResponseWriter, r *http.Request) {
		close(aFetchStarted)
		<-aFetchRelease
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>a"))
	})
	mux.HandleFunc("/b.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html>b"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := offlinecache.NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
	httpClient := wrapper.NewHTTPClient()
	cap := offlinecache.NewCapturer(
		nil, nil, httpClient, httpClient, publicResolver{}, store,
		wrapper.NewJSON(), wrapper.NewIO(), wrapper.NewClock(), 0, zap.NewNop(),
	)
	var allowAdmit atomic.Bool
	allowAdmit.Store(true)
	svc := offlinecache.NewService(
		store, &fixedClassifier{class: offlinecache.ClassSoftware}, cap, nil, wrapper.NewJSON(), 0, 0, nil,
		offlinecache.AdmissionOptions{Controller: &toggleAdmission{allow: &allowAdmit}, RetryInterval: time.Hour}, zap.NewNop(),
	)
	type liveConfigurable interface {
		SetLiveSoftwareObserver(offlinecache.LiveSoftwareObserver)
		SetDisallowHeadless(bool)
	}
	stub := &stubLiveSoftwareObserver{
		handler: func(_ context.Context, item dp1playlist.PlaylistItem, _, _ int) (string, []offlinecache.ObservedResource, error) {
			return item.Source, []offlinecache.ObservedResource{
				{URL: item.Source, Method: "GET", Status: 200, MimeType: "text/html"},
			}, nil
		},
	}
	svc.(liveConfigurable).SetLiveSoftwareObserver(stub)
	svc.(liveConfigurable).SetDisallowHeadless(true)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, svc.Start(ctx))
	defer svc.Stop()

	srcA := srv.URL + "/a.html"
	srcB := srv.URL + "/b.html"
	require.NoError(t, svc.DownloadItem(ctx, dp1playlist.PlaylistItem{Source: srcA}))
	<-aFetchStarted
	// Queue B while A is capturing, then deny admission so B sits deferred after A finishes.
	require.NoError(t, svc.DownloadItem(ctx, dp1playlist.PlaylistItem{Source: srcB}))
	allowAdmit.Store(false)
	close(aFetchRelease)

	require.Eventually(t, func() bool {
		st, err := svc.Status(offlinecache.StatusRequest{Sources: []string{srcA, srcB}})
		if err != nil || len(st.Items) != 2 {
			return false
		}
		bySource := make(map[string]offlinecache.ItemState, 2)
		for _, item := range st.Items {
			bySource[item.Source] = item.State
		}
		return bySource[srcA] == offlinecache.StateReady && bySource[srcB] == offlinecache.StateQueued
	}, 5*time.Second, 20*time.Millisecond)

	// Clearing the last deferred queued item must wake the worker and call FinishBatch immediately.
	require.NoError(t, svc.ClearItem(srcB))
	require.Eventually(t, func() bool {
		stub.mu.Lock()
		defer stub.mu.Unlock()
		return stub.finish == 1
	}, 5*time.Second, 20*time.Millisecond)
}

// A work the live player has played before is revalidated from its
// persistent CEF disk cache, so CDP reports its resources as 304. Those must
// capture as the 200 bodies the page received, while a resource whose
// unconditional refetch fails still leaves the record incomplete.
func TestCaptureObserved_RevalidatedNotModifiedCapturesAsComplete(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/index.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><script src=\"/sketch.js\"></script>"))
	})
	mux.HandleFunc("/sketch.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte("console.log('art');"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	newCapturer := func() offlinecache.Capturer {
		store := offlinecache.NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
		httpClient := wrapper.NewHTTPClient()
		return offlinecache.NewCapturer(nil, nil, httpClient, httpClient, publicResolver{}, store,
			wrapper.NewJSON(), wrapper.NewIO(), wrapper.NewClock(), 0, zap.NewNop())
	}
	item := dp1playlist.PlaylistItem{Source: srv.URL + "/index.html"}

	t.Run("revalidated resources are complete", func(t *testing.T) {
		cap := newCapturer().(offlinecache.ObservedCapturer)
		rec, err := cap.CaptureObserved(context.Background(), item, item.Source, []offlinecache.ObservedResource{
			{URL: srv.URL + "/index.html", Method: "GET", Status: 304, MimeType: "text/html"},
			{URL: srv.URL + "/sketch.js", Method: "GET", Status: 304, MimeType: "application/javascript"},
		})
		require.NoError(t, err)
		assert.True(t, rec.Coverage.Complete, rec.Coverage.Reason)
		require.Len(t, rec.Resources, 2)
		for _, r := range rec.Resources {
			assert.Equal(t, http.StatusOK, r.Status)
			assert.NotEmpty(t, r.SHA256)
		}
	})

	t.Run("a 304 whose refetch fails stays incomplete", func(t *testing.T) {
		cap := newCapturer().(offlinecache.ObservedCapturer)
		rec, err := cap.CaptureObserved(context.Background(), item, item.Source, []offlinecache.ObservedResource{
			{URL: srv.URL + "/index.html", Method: "GET", Status: 304, MimeType: "text/html"},
			{URL: srv.URL + "/gone.js", Method: "GET", Status: 304, MimeType: "application/javascript"},
		})
		require.NoError(t, err)
		assert.False(t, rec.Coverage.Complete)
	})
}
