package dp1_test

// Signature verdict attachment at fetch time (feral-file/ffos-user#307): the
// raw body is verified before the typed decode's field loss and before
// dynamic hydration can rewrite items, and the verdict rides the returned
// playlist through hydration.

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/display-protocol/dp1-go/extension/playlists"
	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mocks"
	"github.com/feral-file/ffos-user/components/feral-controld/sigverify"
)

func signedFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "sigverify", "testdata", "feed-dd875fbe.json"))
	require.NoError(t, err)
	return raw
}

// expectFetch wires the HTTP GET + ReadAll + Unmarshal trio fetchPlaylist
// drives, handing back body verbatim and letting decode populate the typed
// playlist through decodeInto.
func expectFetch(ts *testSetup, url string, body []byte, decodeInto func(*dp1.Playlist)) {
	ts.mockHTTP.EXPECT().Get(url).Return(createMockResponse(http.StatusOK, string(body)), nil)
	ts.mockIO.EXPECT().ReadAll(gomock.Any()).Return(body, nil)
	ts.mockJSON.EXPECT().
		Unmarshal(body, gomock.Any()).
		DoAndReturn(func(_ []byte, v any) error {
			decodeInto(v.(*dp1.Playlist))
			return nil
		})
}

func TestDP1_ProcessPlaylistURL_AttachesVerdict(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	url := "https://feed.example/p.json"
	expectFetch(ts, url, signedFixture(t), func(p *dp1.Playlist) { p.ID = "pl-1" })

	result, err := ts.client.ProcessPlaylistURL(ts.ctx, url, false)

	require.NoError(t, err)
	require.NotNil(t, result.Verification)
	assert.Equal(t, sigverify.StatusValid, result.Verification.Status)
	assert.Equal(t, "feed", result.Verification.Signers[0].Role)
}

func TestDP1_ProcessPlaylistURLForCast_AttachesVerdict(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	url := "https://feed.example/p.json"
	expectFetch(ts, url, []byte(`{"dpVersion":"1.1.0","title":"t","items":[{"source":"https://example.com/a.html"}]}`), func(p *dp1.Playlist) { p.ID = "pl-1" })

	result, _, err := ts.client.ProcessPlaylistURLForCast(ts.ctx, url, nil)

	require.NoError(t, err)
	require.NotNil(t, result.Verification)
	assert.Equal(t, sigverify.StatusUnsigned, result.Verification.Status)
}

// TestDP1_ProcessPlaylistURL_VerdictSurvivesDynamicHydration pins the
// by-value struct copy hydration relies on: the verdict computed on the
// fetched bytes is still on the playlist after its items were replaced by
// resolver output.
func TestDP1_ProcessPlaylistURL_VerdictSurvivesDynamicHydration(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	url := "https://feed.example/dynamic.json"
	body := []byte(createPlaylistJSON())
	expectFetch(ts, url, body, func(p *dp1.Playlist) {
		p.DynamicQuery = &playlists.DynamicQuery{
			Profile:  dp1playlist.ProfileGraphQLV1,
			Endpoint: "https://example.com/graphql",
			Query:    `query { items(limit: {{limit}}, offset: {{offset}}) { id title source } }`,
			ResponseMapping: playlists.ResponseMapping{
				ItemsPath:  "data.items",
				ItemSchema: "dp1/1.0",
			},
		}
	})
	resolved := `{"data":{"items":[
		{"id":"385f79b6-a45f-4c1c-8080-e93a192adccc","title":"A","source":"https://media.example/a"},
		{"id":"485f79b6-a45f-4c1c-8080-e93a192adccd","title":"B","source":"https://media.example/b"}
	]}}`
	ts.mockHTTP.EXPECT().
		Do(gomock.Any()).
		DoAndReturn(func(req *http.Request) (*http.Response, error) {
			assertGraphQLHydration(t, req, strconv.Itoa(dp1.MAX_PLAYLIST_ITEMS_LIMIT), "0")
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(resolved))}, nil
		})

	result, err := ts.client.ProcessPlaylistURL(ts.ctx, url, false)

	require.NoError(t, err)
	assert.Len(t, result.Items, 2, "hydration replaced the items")
	require.NotNil(t, result.Original)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(body)), result.Original.SHA256)
	require.Equal(t, "unsigned", result.Original.Verification)
	require.NotNil(t, result.Verification, "verdict must survive hydration")
	assert.Equal(t, sigverify.StatusUnsigned, result.Verification.Status)
}

// TestDP1_ProcessPlaylistURL_BodyOverCap_Rejected pins the fetched-body bound:
// the reader handed to ReadAll is limited to one byte past the cap, and a
// body that fills it is refused before decoding or verification.
func TestDP1_ProcessPlaylistURL_BodyOverCap_Rejected(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	url := "https://feed.example/huge.json"
	ts.mockHTTP.EXPECT().Get(url).Return(createMockResponse(http.StatusOK, "{}"), nil)
	ts.mockIO.EXPECT().
		ReadAll(gomock.Any()).
		DoAndReturn(func(r io.Reader) ([]byte, error) {
			// Prove the reader is capped: draining it must stop at cap+1
			// no matter how much the body offers.
			n, _ := io.Copy(io.Discard, r)
			assert.LessOrEqual(t, n, int64(dp1.MaxPlaylistBodyBytes+1))
			return make([]byte, dp1.MaxPlaylistBodyBytes+1), nil
		})

	_, err := ts.client.ProcessPlaylistURL(ts.ctx, url, false)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "body exceeds")
}

// TestDP1_ProcessPlaylistURLForCast_FormattedSizeNearRealResponse_Admitted pins
// the bound against the bytes a real fetch actually sees, not the
// compact-JSON byte count the issue measured: feralfile.com serves these
// documents formatted, and crystalline-work-sdk is 11,854,155 bytes as
// fetched (2026-11-05) against 8,904,417 bytes compact — a ~33% gap from
// whitespace alone. A bound sized against the smaller figure (as
// MaxPlaylistBodyBytes was before this test) would still refuse the issue's
// own required document.
func TestDP1_ProcessPlaylistURLForCast_FormattedSizeNearRealResponse_Admitted(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	const crystallineWorkSDKFetchedBytes = 11854155
	require.Less(t, crystallineWorkSDKFetchedBytes, dp1.MaxPlaylistBodyBytes,
		"MaxPlaylistBodyBytes must stay sized against the real HTTP response, not the compact-JSON figure")

	url := "https://feed.example/crystalline-work-sdk.json"
	// contentrating.ValidatePlaylistFragment runs on the raw bytes ahead of
	// the (mocked) decode, so the body must still be valid JSON — padded
	// inside a string member to reach the real fetched size without
	// breaking the schema: an unknown member takes it, the title being capped at
	// 200 characters.
	const prefix = `{"dpVersion":"1.1.0","title":"t","items":[{"source":"https://example.com/a.html"}],"padding":"`
	const suffix = `"}`
	padding := strings.Repeat("x", crystallineWorkSDKFetchedBytes-len(prefix)-len(suffix))
	body := []byte(prefix + padding + suffix)
	require.Len(t, body, crystallineWorkSDKFetchedBytes)
	expectFetch(ts, url, body, func(p *dp1.Playlist) { p.ID = "crystalline-work-sdk" })

	result, _, err := ts.client.ProcessPlaylistURLForCast(ts.ctx, url, nil)

	require.NoError(t, err)
	assert.Equal(t, "crystalline-work-sdk", result.ID)
}

// TestDP1_ProcessPlaylistURL_VerificationDisabled_NoVerdict: the config kill
// switch leaves the playlist verdict-less, which every reporter treats as
// "not verified" and omits.
func TestDP1_ProcessPlaylistURL_VerificationDisabled_NoVerdict(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	logger := zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel))
	mockHTTP := mocks.NewMockHTTPClient(ctrl)
	mockIO := mocks.NewMockIO(ctrl)
	mockJSON := mocks.NewMockJSON(ctrl)
	client := dp1.New(mockHTTP, mockJSON, mockIO, logger, false, false)

	url := "https://feed.example/p.json"
	body := signedFixture(t)
	mockHTTP.EXPECT().Get(url).Return(createMockResponse(http.StatusOK, string(body)), nil)
	mockIO.EXPECT().ReadAll(gomock.Any()).Return(body, nil)
	mockJSON.EXPECT().Unmarshal(body, gomock.Any()).Return(nil)

	result, err := client.ProcessPlaylistURL(t.Context(), url, false)

	require.NoError(t, err)
	assert.Nil(t, result.Verification)
	require.NotNil(t, result.Original)
	require.Equal(t, "unchecked", result.Original.Verification)
}

func TestCachedOriginalRequiresVerifiableBytes(t *testing.T) {
	for _, raw := range [][]byte{[]byte(`{"items":[]}`), []byte(`{"signatures":[{}]}`)} {
		var p dp1.Playlist
		p.BindCachedOriginal(raw)
		require.Nil(t, p.Original)
		require.Nil(t, p.Verification)
	}
	var p dp1.Playlist
	raw := signedFixture(t)
	p.BindCachedOriginal(raw)
	require.NotNil(t, p.Original)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(raw)), p.Original.SHA256)
	require.Equal(t, "valid", p.Original.Verification)
	require.Nil(t, p.Verification)
}
