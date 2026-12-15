package dp1_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/display-protocol/dp1-go/extension/playlists"
	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/google/uuid"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mocks"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
)

type testSetup struct {
	ctrl     *gomock.Controller
	ctx      context.Context
	mockHTTP *mocks.MockHTTPClient
	mockJSON *mocks.MockJSON
	mockIO   *mocks.MockIO
	client   dp1.DP1
}

func setup(t *testing.T) *testSetup {
	ctrl := gomock.NewController(t)
	logger := zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel))
	ctx := context.Background()

	// Dependencies
	mockHTTPClient := mocks.NewMockHTTPClient(ctrl)
	mockJSON := mocks.NewMockJSON(ctrl)
	mockIO := mocks.NewMockIO(ctrl)

	client := dp1.New(mockHTTPClient, mockJSON, mockIO, logger, false, true)

	// Catalog editions are decoded one at a time through the JSON wrapper;
	// decode those for real. Matched on the target type, so it never takes a
	// call a test expects for a whole document.
	mockJSON.EXPECT().
		Unmarshal(gomock.Any(), gomock.AssignableToTypeOf(&dp1playlist.PlaylistItem{})).
		DoAndReturn(func(data []byte, v interface{}) error { return json.Unmarshal(data, v) }).
		AnyTimes()

	return &testSetup{
		ctrl:     ctrl,
		ctx:      ctx,
		mockHTTP: mockHTTPClient,
		mockJSON: mockJSON,
		mockIO:   mockIO,
		client:   client,
	}
}

func (ts *testSetup) teardown() {
	ts.ctrl.Finish()
}

// Helper function to create a mock HTTP response
func createMockResponse(statusCode int, body string) *http.Response {
	return &http.Response{
		StatusCode: statusCode,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// Helper function to create a mock playlist JSON
const item1ID = "44444444-4444-4444-8444-444444444444"

func createPlaylistJSON() string {
	return `{
		"dpVersion": "1.1.0",
		"title": "Test Playlist",
		"items": [
			{
				"id": "` + item1ID + `",
				"title": "Test Item 1",
				"source": "http://example.com/video1.mp4",
				"duration": 300,
				"license": "open"
			}
		],
		"defaults": {
			"duration": 300
		}
	}`
}

// Helper function to create a mock dynamic playlist JSON
func createDynamicPlaylistJSON() string {
	return `{
		"dpVersion": "1.1.0",
		"title": "Test Playlist",
		"items": [
			{
				"id": "` + item1ID + `",
				"title": "Test Item 1",
				"source": "http://example.com/video1.mp4",
				"duration": 300,
				"license": "open"
			}
		],
		"defaults": {
			"duration": 300
		},
		"dynamicQueries": [
			{
				"endpoint": "https://indexer-v2.feralfile.com/graphql",
				"params": {
					"limit": "50",
					"offset": "0"
				}
			}
		]
	}`
}

func TestDP1_ProcessPlaylistURL_Success(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	url := "http://example.com/playlist.json"
	playlistJSON := createPlaylistJSON()

	// Expect HTTP GET request
	ts.mockHTTP.EXPECT().
		Get(url).
		Return(createMockResponse(http.StatusOK, playlistJSON), nil)

	// Expect IO ReadAll
	ts.mockIO.EXPECT().
		ReadAll(gomock.Any()).
		Return([]byte(playlistJSON), nil)

	// Expect JSON unmarshal
	ts.mockJSON.EXPECT().
		Unmarshal([]byte(playlistJSON), gomock.Any()).
		DoAndReturn(func(data []byte, v interface{}) error {
			// Simulate successful unmarshaling by setting the playlist
			playlist := v.(*dp1.Playlist)
			playlist.Items = []dp1playlist.PlaylistItem{
				{
					ID:       item1ID,
					Title:    "Test Item 1",
					Source:   "http://example.com/video1.mp4",
					Duration: float64Ptr(300),
					License:  "open",
				},
			}
			// Note: Defaults will be nil, so DEFAULT_DURATION will be used
			return nil
		})

	// Test
	result, err := ts.client.ProcessPlaylistURL(ts.ctx, url, false)
	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Len(t, result.Items, 1)
	assert.Equal(t, item1ID, result.Items[0].ID)
	assert.Equal(t, "Test Item 1", result.Items[0].Title)
	assert.Equal(t, 300.0, *result.Items[0].Duration)
	assert.Equal(t, "open", result.Items[0].License)
}

// TestDP1_ProcessPlaylistURL_LegacyDynamicQueriesUnsupported pins that a
// fetched playlist naming the shut-down Feral File indexer through the legacy
// `dynamicQueries` array is refused by name. The test's mocks carry no HTTP
// expectation past the document fetch, so any request to the indexer fails it.
func TestDP1_ProcessPlaylistURL_LegacyDynamicQueriesUnsupported(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	url := "http://example.com/dynamic-playlist.json"
	playlistJSON := createDynamicPlaylistJSON()

	ts.mockHTTP.EXPECT().
		Get(url).
		Return(createMockResponse(http.StatusOK, playlistJSON), nil)
	ts.mockIO.EXPECT().
		ReadAll(gomock.Any()).
		Return([]byte(playlistJSON), nil)
	ts.mockJSON.EXPECT().
		Unmarshal([]byte(playlistJSON), gomock.Any()).
		DoAndReturn(func(data []byte, v interface{}) error { return json.Unmarshal(data, v) })

	result, err := ts.client.ProcessPlaylistURL(ts.ctx, url, false)
	assert.ErrorIs(t, err, dp1.ErrLegacyDynamicQueriesUnsupported)
	assert.Nil(t, result)
}

func TestDP1_ProcessPlaylistURL_HTTPError(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	url := "http://example.com/playlist.json"

	// Expect HTTP GET request to fail
	ts.mockHTTP.EXPECT().
		Get(url).
		Return(nil, errors.New("network error"))

	// Test
	result, err := ts.client.ProcessPlaylistURL(ts.ctx, url, false)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "network error")
}

func TestDP1_ProcessPlaylistURL_HTTPStatusCodeError(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	url := "http://example.com/playlist.json"

	// Expect HTTP GET request to return error status
	ts.mockHTTP.EXPECT().
		Get(url).
		Return(createMockResponse(http.StatusNotFound, "Not Found"), nil)

	// Test
	result, err := ts.client.ProcessPlaylistURL(ts.ctx, url, false)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "fetch playlist failed")
}

func TestDP1_ProcessPlaylistURL_ReadAllError(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	url := "http://example.com/playlist.json"

	// Expect HTTP GET request
	ts.mockHTTP.EXPECT().
		Get(url).
		Return(createMockResponse(http.StatusOK, "test"), nil)

	// Expect IO ReadAll to fail
	ts.mockIO.EXPECT().
		ReadAll(gomock.Any()).
		Return(nil, errors.New("read error"))

	// Test
	result, err := ts.client.ProcessPlaylistURL(ts.ctx, url, false)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "read error")
}

func TestDP1_ProcessPlaylistURL_JSONUnmarshalError(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	url := "http://example.com/playlist.json"
	playlistJSON := createPlaylistJSON()

	// Expect HTTP GET request
	ts.mockHTTP.EXPECT().
		Get(url).
		Return(createMockResponse(http.StatusOK, playlistJSON), nil)

	// Expect IO ReadAll
	ts.mockIO.EXPECT().
		ReadAll(gomock.Any()).
		Return([]byte(playlistJSON), nil)

	// Expect JSON unmarshal to fail
	ts.mockJSON.EXPECT().
		Unmarshal([]byte(playlistJSON), gomock.Any()).
		Return(errors.New("json error"))

	// Test
	result, err := ts.client.ProcessPlaylistURL(ts.ctx, url, false)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "json error")
}

// TestDP1_ProcessDynamicPlaylist_LegacyDynamicQueriesUnsupported pins the
// refusal on every resolution entry point, with no request made: setup's
// HTTP mock has no expectation, so any network call fails the test.
func TestDP1_ProcessDynamicPlaylist_LegacyDynamicQueriesUnsupported(t *testing.T) {
	playlist := dp1.Playlist{
		Playlist: dp1playlist.Playlist{
			Items: []dp1playlist.PlaylistItem{
				{
					ID:       "original1",
					Title:    "Original Item",
					Source:   "http://example.com/original.mp4",
					Duration: float64Ptr(300),
					License:  "open",
				},
			},
		},
		DynamicQueries: []dp1.LegacyDynamicQuery{
			{
				Endpoint: "https://indexer-v2.feralfile.com/graphql",
				Params:   map[string]string{"owners": "0xabc"},
			},
		},
	}

	t.Run("ProcessDynamicPlaylist minimal", func(t *testing.T) {
		ts := setup(t)
		defer ts.teardown()
		result, err := ts.client.ProcessDynamicPlaylist(ts.ctx, playlist, true)
		assert.ErrorIs(t, err, dp1.ErrLegacyDynamicQueriesUnsupported)
		assert.Contains(t, err.Error(), "no longer supported")
		assert.Nil(t, result)
	})
	t.Run("ProcessDynamicPlaylist", func(t *testing.T) {
		ts := setup(t)
		defer ts.teardown()
		result, err := ts.client.ProcessDynamicPlaylist(ts.ctx, playlist, false)
		assert.ErrorIs(t, err, dp1.ErrLegacyDynamicQueriesUnsupported)
		assert.Nil(t, result)
	})
	t.Run("HydrateDynamicPlaylist", func(t *testing.T) {
		ts := setup(t)
		defer ts.teardown()
		result, err := ts.client.HydrateDynamicPlaylist(ts.ctx, playlist)
		assert.ErrorIs(t, err, dp1.ErrLegacyDynamicQueriesUnsupported)
		assert.Nil(t, result)
	})
	t.Run("ProcessDynamicPlaylistForCast", func(t *testing.T) {
		ts := setup(t)
		defer ts.teardown()
		result, _, err := ts.client.ProcessDynamicPlaylistForCast(ts.ctx, playlist, nil)
		assert.ErrorIs(t, err, dp1.ErrLegacyDynamicQueriesUnsupported)
		assert.Nil(t, result)
	})
}

func TestDP1_ProcessDynamicPlaylist_SpecDynamicQuery_SingleFetch(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	body := `{"data":{"items":[
		{"id":"385f79b6-a45f-4c1c-8080-e93a192adccc","title":"FromIndexer","source":"https://media.example/a"},
		{"id":"485f79b6-a45f-4c1c-8080-e93a192adccd","title":"FromIndexer2","source":"https://media.example/b"}
	]}}`
	ts.mockHTTP.EXPECT().
		Do(gomock.Any()).
		DoAndReturn(func(req *http.Request) (*http.Response, error) {
			assertGraphQLHydration(t, req, strconv.Itoa(dp1.MAX_PLAYLIST_ITEMS_LIMIT), "0")
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})

	playlist := dp1.Playlist{
		Playlist: dp1playlist.Playlist{
			DynamicQuery: &playlists.DynamicQuery{
				Profile:  dp1playlist.ProfileGraphQLV1,
				Endpoint: "https://example.com/graphql",
				Query:    `query { items(limit: {{limit}}, offset: {{offset}}) { id title source } }`,
				ResponseMapping: playlists.ResponseMapping{
					ItemsPath:  "data.items",
					ItemSchema: "dp1/1.0",
				},
			},
		},
	}

	result, err := ts.client.ProcessDynamicPlaylist(ts.ctx, playlist, false)
	assert.NoError(t, err)
	assert.Len(t, result.Items, 2)
	assert.Equal(t, "FromIndexer", result.Items[0].Title)
	assert.Equal(t, "FromIndexer2", result.Items[1].Title)
}

func TestDP1_ProcessDynamicPlaylist_SpecDynamicQuery_PrefersOverLegacy(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	body := `{"data":{"items":[
		{"id":"385f79b6-a45f-4c1c-8080-e93a192adccc","title":"SpecOnly","source":"https://media.example/a"}
	]}}`
	ts.mockHTTP.EXPECT().
		Do(gomock.Any()).
		DoAndReturn(func(req *http.Request) (*http.Response, error) {
			assertGraphQLHydration(t, req, strconv.Itoa(dp1.MAX_PLAYLIST_ITEMS_LIMIT), "0")
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})

	playlist := dp1.Playlist{
		Playlist: dp1playlist.Playlist{
			DynamicQuery: &playlists.DynamicQuery{
				Profile:  dp1playlist.ProfileGraphQLV1,
				Endpoint: "https://example.com/graphql",
				Query:    `query { x(limit: {{limit}}, offset: {{offset}}) { id title source } }`,
				ResponseMapping: playlists.ResponseMapping{
					ItemsPath:  "data.items",
					ItemSchema: "dp1/1.0",
				},
			},
		},
		DynamicQueries: []dp1.LegacyDynamicQuery{
			{
				Endpoint: "https://indexer-v2.feralfile.com/graphql",
				Params:   map[string]string{"limit": "50"},
			},
		},
	}

	result, err := ts.client.ProcessDynamicPlaylist(ts.ctx, playlist, false)
	assert.NoError(t, err)
	assert.Len(t, result.Items, 1)
	assert.Equal(t, "SpecOnly", result.Items[0].Title)
}

func TestDP1_ProcessDynamicPlaylist_SpecDynamicQuery_PaginationTwoPages(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	// Non-minimal uses MAX_PLAYLIST_ITEMS_LIMIT per page. First response fills a full page; second is short → two HTTP calls.
	firstBatch := make([]string, dp1.MAX_PLAYLIST_ITEMS_LIMIT)
	for i := range firstBatch {
		id := uuid.New().String()
		firstBatch[i] = fmt.Sprintf(`{"id":"%s","title":"p1","source":"https://media.example/%d"}`, id, i)
	}
	secondBatch := []string{
		`{"id":"585f79b6-a45f-4c1c-8080-e93a192adccc","title":"Page2","source":"https://media.example/p2"}`,
	}
	body1 := `{"data":{"items":[` + strings.Join(firstBatch, ",") + `]}}`
	body2 := `{"data":{"items":[` + strings.Join(secondBatch, ",") + `]}}`

	gomock.InOrder(
		ts.mockHTTP.EXPECT().
			Do(gomock.Any()).
			DoAndReturn(func(req *http.Request) (*http.Response, error) {
				assertGraphQLHydration(t, req, strconv.Itoa(dp1.MAX_PLAYLIST_ITEMS_LIMIT), "0")
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body1))}, nil
			}),
		ts.mockHTTP.EXPECT().
			Do(gomock.Any()).
			DoAndReturn(func(req *http.Request) (*http.Response, error) {
				assertGraphQLHydration(t, req, strconv.Itoa(dp1.MAX_PLAYLIST_ITEMS_LIMIT), strconv.Itoa(dp1.MAX_PLAYLIST_ITEMS_LIMIT))
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body2))}, nil
			}),
	)

	playlist := dp1.Playlist{
		Playlist: dp1playlist.Playlist{
			DynamicQuery: &playlists.DynamicQuery{
				Profile:  dp1playlist.ProfileGraphQLV1,
				Endpoint: "https://example.com/graphql",
				Query:    `query { items(limit: {{limit}}, offset: {{offset}}) { id title source } }`,
				ResponseMapping: playlists.ResponseMapping{
					ItemsPath:  "data.items",
					ItemSchema: "dp1/1.0",
				},
			},
		},
	}

	result, err := ts.client.ProcessDynamicPlaylist(ts.ctx, playlist, false)
	assert.NoError(t, err)
	assert.Len(t, result.Items, dp1.MAX_PLAYLIST_ITEMS_LIMIT+1)
	assert.Equal(t, "Page2", result.Items[dp1.MAX_PLAYLIST_ITEMS_LIMIT].Title)
}

// An unscheduled display request carries the whole resolved list, as the
// refresher will a moment later, never a first-50 cut: a startItem naming a
// work past such a cut opened the display at item 0 (feral-file/feral-file#3636).
func TestDP1_ProcessDynamicPlaylistForCast_NonScheduledReturnsTheWholeResolvedList(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	firstBatch := make([]string, dp1.CAST_PLAYLIST_ITEMS_LIMIT)
	for i := range firstBatch {
		firstBatch[i] = fmt.Sprintf(`{"id":"%s","title":"item-%d","source":"https://media.example/%d"}`, uuid.New().String(), i, i)
	}
	body := `{"data":{"items":[` + strings.Join(firstBatch, ",") + `]}}`

	ts.mockHTTP.EXPECT().
		Do(gomock.Any()).
		DoAndReturn(func(req *http.Request) (*http.Response, error) {
			assertGraphQLHydration(t, req, strconv.Itoa(dp1.MAX_PLAYLIST_ITEMS_LIMIT), "0")
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})

	playlist := dp1.Playlist{
		Playlist: dp1playlist.Playlist{
			DynamicQuery: &playlists.DynamicQuery{
				Profile:  dp1playlist.ProfileGraphQLV1,
				Endpoint: "https://example.com/graphql",
				Query:    `query { items(limit: {{limit}}, offset: {{offset}}) { id title source } }`,
				ResponseMapping: playlists.ResponseMapping{
					ItemsPath:  "data.items",
					ItemSchema: "dp1/1.0",
				},
			},
		},
	}

	result, _, err := ts.client.ProcessDynamicPlaylistForCast(ts.ctx, playlist, nil)
	assert.NoError(t, err)
	require.Len(t, result.Items, dp1.CAST_PLAYLIST_ITEMS_LIMIT)
	assert.Equal(t, "item-60", result.Items[60].Title, "order is the resolver's, unchanged")
}

func TestDP1_ProcessDynamicPlaylistForCast_ScheduledStopsAtCastLimit(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	firstBatch := make([]string, dp1.CAST_PLAYLIST_ITEMS_LIMIT)
	displayAt := "2026-07-22T12:30:00Z"
	for i := range firstBatch {
		extra := ""
		if i == dp1.MINIMAL_PLAYLIST_ITEMS_LIMIT+10 {
			extra = fmt.Sprintf(`,"displayAt":%q`, displayAt)
		}
		firstBatch[i] = fmt.Sprintf(`{"id":"%s","title":"item-%d","source":"https://media.example/%d"%s}`, uuid.New().String(), i, i, extra)
	}
	body := `{"data":{"items":[` + strings.Join(firstBatch, ",") + `]}}`

	ts.mockHTTP.EXPECT().
		Do(gomock.Any()).
		DoAndReturn(func(req *http.Request) (*http.Response, error) {
			assertGraphQLHydration(t, req, strconv.Itoa(dp1.MAX_PLAYLIST_ITEMS_LIMIT), "0")
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})

	playlist := dp1.Playlist{
		Playlist: dp1playlist.Playlist{
			DynamicQuery: &playlists.DynamicQuery{
				Profile:  dp1playlist.ProfileGraphQLV1,
				Endpoint: "https://example.com/graphql",
				Query:    `query { items(limit: {{limit}}, offset: {{offset}}) { id title source displayAt } }`,
				ResponseMapping: playlists.ResponseMapping{
					ItemsPath:  "data.items",
					ItemSchema: "dp1/1.0",
				},
			},
		},
	}

	result, _, err := ts.client.ProcessDynamicPlaylistForCast(ts.ctx, playlist, nil)
	assert.NoError(t, err)
	assert.Len(t, result.Items, dp1.CAST_PLAYLIST_ITEMS_LIMIT)
	assert.Equal(t, displayAt, *result.Items[dp1.MINIMAL_PLAYLIST_ITEMS_LIMIT+10].DisplayAt)
}

func TestDP1_ProcessDynamicPlaylist_NoQueriesError(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	playlist := dp1.Playlist{
		DynamicQueries: []dp1.LegacyDynamicQuery{},
	}

	// Test
	result, err := ts.client.ProcessDynamicPlaylist(ts.ctx, playlist, false)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "playlist has no dynamic query configuration")
}

// TestDP1_ProcessDynamicPlaylist_SpecDynamicQuery_InlineManifestValidation pins
// per-item acceptance of dynamicQuery results (§4.6.2): an item whose
// inlineManifest does not conform is discarded and the valid ones are shown.
// Both directions are pinned: a test that only asserted the discard would pass
// just as well if validation had become indiscriminate.
func TestDP1_ProcessDynamicPlaylist_SpecDynamicQuery_InlineManifestValidation(t *testing.T) {
	// locale is one of the ref-manifest schema's four required fields
	// (refVersion, id, created, locale), so dropping it is the smallest
	// realistic way for a resolver to emit a manifest that does not conform.
	const validManifest = `{"refVersion":"1.1.0","id":"m1","created":"2026-01-01T00:00:00Z","locale":"en",` +
		`"metadata":{"title":"Manifest Title","artists":[{"id":"","name":"Manifest Artist"}]}}`
	const manifestMissingLocale = `{"refVersion":"1.1.0","id":"m1","created":"2026-01-01T00:00:00Z",` +
		`"metadata":{"title":"Manifest Title"}}`

	tests := []struct {
		name           string
		inlineManifest string
		wantDiscard    bool
	}{
		{name: "valid manifest hydrates and is carried on the item", inlineManifest: validManifest},
		{name: "malformed manifest discards only its item", inlineManifest: manifestMissingLocale, wantDiscard: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := setup(t)
			defer ts.teardown()

			body := `{"data":{"items":[
				{"id":"385f79b6-a45f-4c1c-8080-e93a192adccc","title":"FromIndexer","source":"https://media.example/a",
				 "inlineManifest":` + tt.inlineManifest + `},
				{"id":"485f79b6-a45f-4c1c-8080-e93a192adccd","title":"NoManifest","source":"https://media.example/b"}
			]}}`
			ts.mockHTTP.EXPECT().
				Do(gomock.Any()).
				DoAndReturn(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
				})

			playlist := dp1.Playlist{
				Playlist: dp1playlist.Playlist{
					DynamicQuery: &playlists.DynamicQuery{
						Profile:  dp1playlist.ProfileGraphQLV1,
						Endpoint: "https://example.com/graphql",
						Query:    `query { items(limit: {{limit}}, offset: {{offset}}) { id title source } }`,
						ResponseMapping: playlists.ResponseMapping{
							ItemsPath:  "data.items",
							ItemSchema: "dp1/1.0",
						},
					},
				},
			}

			result, err := ts.client.ProcessDynamicPlaylist(ts.ctx, playlist, false)
			require.NoError(t, err)
			if tt.wantDiscard {
				require.Len(t, result.Items, 1)
				assert.Equal(t, "NoManifest", result.Items[0].Title)
				return
			}
			require.Len(t, result.Items, 2)
			assert.JSONEq(t, tt.inlineManifest, string(result.Items[0].InlineManifest))
			assert.Empty(t, result.Items[1].InlineManifest)
		})
	}
}

// A discarded item shortens its page, so paging has to count it: otherwise one
// bad item on a full page ends the walk and every later page is silently lost.
// The total of discarded items is bounded, so a resolver repeating a partly
// broken page cannot page forever, and a response with no valid item at all is
// refused rather than displayed as an empty playlist.
func TestDP1_ProcessDynamicPlaylist_SpecDynamicQuery_DiscardedItemKeepsPaging(t *testing.T) {
	page := func(valid, invalid int) string {
		items := make([]string, 0, valid+invalid)
		for range invalid {
			items = append(items, `{"id":"`+uuid.New().String()+`","title":"bad","source":"https://media.example/x","contentRating":123}`)
		}
		for range valid {
			items = append(items, `{"id":"`+uuid.New().String()+`","title":"ok","source":"https://media.example/a"}`)
		}
		return `{"data":{"items":[` + strings.Join(items, ",") + `]}}`
	}
	const full = dp1.MAX_PLAYLIST_ITEMS_LIMIT

	tests := []struct {
		name      string
		pages     []string
		wantItems int
		wantErr   bool
	}{
		{name: "bad item on a full page keeps paging", pages: []string{page(full-1, 1), page(2, 0)}, wantItems: full + 1},
		{name: "wholly invalid page ends the walk", pages: []string{page(full, 0), page(0, full)}, wantItems: full},
		// A resolver ignoring {{offset}}: uncapped caller, so only the discard
		// bound ends it. Times() fails the test on a third request.
		{name: "repeating partly broken page stops at the discard bound", pages: []string{page(1, full-1), page(1, full-1)}, wantItems: 2},
		{name: "no valid item at all is refused", pages: []string{page(0, full)}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := setup(t)
			defer ts.teardown()

			calls := 0
			ts.mockHTTP.EXPECT().
				Do(gomock.Any()).
				DoAndReturn(func(*http.Request) (*http.Response, error) {
					body := tt.pages[calls]
					calls++
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
				}).Times(len(tt.pages))

			result, err := ts.client.ProcessDynamicPlaylist(ts.ctx, dp1.Playlist{
				Playlist: dp1playlist.Playlist{
					DynamicQuery: &playlists.DynamicQuery{
						Profile:  dp1playlist.ProfileGraphQLV1,
						Endpoint: "https://example.com/graphql",
						Query:    `query { items(limit: {{limit}}, offset: {{offset}}) { id title source } }`,
						ResponseMapping: playlists.ResponseMapping{
							ItemsPath:  "data.items",
							ItemSchema: "dp1/1.0",
						},
					},
				},
			}, false)

			if tt.wantErr {
				assert.ErrorIs(t, err, dp1.ErrPlaylistInvalid)
				assert.Nil(t, result)
				return
			}
			require.NoError(t, err)
			assert.Len(t, result.Items, tt.wantItems)
		})
	}
}

func float64Ptr(f float64) *float64 {
	return &f
}

// assertGraphQLHydration checks dp1-go hydrated {{limit}} and {{offset}} into the POST JSON body.
func assertGraphQLHydration(t *testing.T, req *http.Request, wantLimit, wantOffset string) {
	t.Helper()
	b, err := io.ReadAll(req.Body)
	assert.NoError(t, err)
	var env struct {
		Query string `json:"query"`
	}
	assert.NoError(t, json.Unmarshal(b, &env))
	assert.Contains(t, env.Query, "limit: "+wantLimit)
	assert.Contains(t, env.Query, "offset: "+wantOffset)
}

// A resolver's hydrated items must not smuggle a contentRating of the WRONG
// TYPE past the policy matrix. Controld adds no second validation pass: dp1-go's
// own hydration validates every item against the content-rating extension
// overlay and discards a failing one (see processDynamicPlaylistSpec). Here the
// bad item is the only one, so this pins that the refusal and its
// classification still reach the transports.
//
// Note the value under test is a NUMBER, not an unknown string. An unrecognized
// STRING is not a rejection case at all: DP-1 §3.3 (display-protocol/dp1#52)
// settles that a rating this build does not know is treated as unrated and the
// document is never refused for it. Only a non-string remains schema-invalid —
// see TestDisplayPlaylistAcceptsAnUnknownRatingStringEndToEnd for the accepting
// half of the same rule.
func TestDP1_ProcessDynamicPlaylist_RejectsWrongTypedResolvedRatings(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	body := `{"data":{"items":[{"id":"` + uuid.New().String() + `","title":"bad","source":"https://media.example/0","contentRating":123}]}}`
	ts.mockHTTP.EXPECT().
		Do(gomock.Any()).
		DoAndReturn(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}).AnyTimes()

	playlist := dp1.Playlist{
		Playlist: dp1playlist.Playlist{
			DynamicQuery: &playlists.DynamicQuery{
				Profile:  dp1playlist.ProfileGraphQLV1,
				Endpoint: "https://example.com/graphql",
				Query:    `query { items(limit: {{limit}}, offset: {{offset}}) { id title source } }`,
				ResponseMapping: playlists.ResponseMapping{
					ItemsPath:  "data.items",
					ItemSchema: "dp1/1.0",
				},
			},
		},
	}

	_, _, err := ts.client.ProcessDynamicPlaylistForCast(ts.ctx, playlist, nil)
	require.Error(t, err)
	// Pointer only — the validator's own message, which can quote the offending
	// value, must not survive into an error returned to a sender.
	assert.ErrorContains(t, err, "contentRating")
	assert.NotContains(t, err.Error(), "invalid playlist item",
		"dp1-go's message must not be carried through verbatim")
	// Malformed CONTENT from a resolver must reach the transports as the
	// documented playlistInvalid classification, the same as a malformed inline
	// or fetched document — not as a generic 500.
	assert.ErrorIs(t, err, dp1.ErrPlaylistInvalid)
}

// A vendor itemSchema is refused by name before any request. The retired
// Raster wallet walk (`raster/tokensOwned/1.0`, feral-file/feral-file#3576)
// is pinned here explicitly: an older ff-app still sends it, and the device
// must answer with a named error rather than page api.raster.art (which
// now needs a key the device does not carry) or validate Raster nodes as
// DP-1 items. Its `pagination` block decodes without error and is ignored.
func TestDP1_ProcessDynamicPlaylist_VendorItemSchemaIsRefusedByName(t *testing.T) {
	for _, schema := range []string{"raster/tokensOwned/1.0", "objkt/collection/2.0"} {
		t.Run(schema, func(t *testing.T) {
			ts := setup(t)
			defer ts.teardown()
			// No mockHTTP expectation: any request fails the test.
			doc := `{"dpVersion":"1.0.0","id":"p","title":"t","items":[],"dynamicQuery":{` +
				`"profile":"graphql-v1","endpoint":"https://api.raster.art/graphql","method":"POST",` +
				`"query":"query($after: String) { tokensOwned(after: $after) { nodes { id } } }",` +
				`"responseMapping":{"itemsPath":"data.tokensOwned.nodes","itemSchema":"` + schema + `"},` +
				`"pagination":{"variable":"after","cursorPath":"data.tokensOwned.pageInfo.endCursor","hasNextPath":"data.tokensOwned.pageInfo.hasNextPage"}}}`
			var playlist dp1.Playlist
			require.NoError(t, json.Unmarshal([]byte(doc), &playlist))

			result, err := ts.client.ProcessDynamicPlaylist(t.Context(), playlist, false)
			require.Error(t, err)
			assert.Nil(t, result)
			assert.ErrorIs(t, err, dp1.ErrUnsupportedItemSchema)
			assert.Contains(t, err.Error(), `"`+schema+`"`)
		})
	}
}
