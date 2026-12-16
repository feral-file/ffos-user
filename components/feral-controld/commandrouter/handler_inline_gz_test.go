package commandrouter_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/control"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mocks"
	"github.com/feral-file/ffos-user/components/feral-controld/sigverify"
)

func gzipB64(t *testing.T, doc []byte) string {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	_, err := zw.Write(doc)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// TestCommandHandler_Process_DisplayPlaylist_InlineGz_SameVerdictAsPlain is
// the end-to-end pin for dp1_call_gz (feral-file#3597 constraint 3): a
// signed document sent compressed by a sealed controller (a display grant
// included) is decoded and verified on the exact document bytes, so its
// verdict is the one the plain form gets, and the arguments forwarded to the
// player carry no compressed member.
func TestCommandHandler_Process_DisplayPlaylist_InlineGz_SameVerdictAsPlain(t *testing.T) {
	doc := bytes.TrimSpace(signedFixture(t))
	require.Equal(t, sigverify.StatusValid, sigverify.Verify(doc).Status, "fixture sanity")
	gz := gzipB64(t, doc)

	for _, tc := range []struct {
		role    control.Role
		request string
	}{
		{control.RoleController, `{"dp1_call_gz":"` + gz + `"}`},
		{control.RoleDisplay, `{"intent":{"action":"now_display"},"dp1_call_gz":"` + gz + `"}`},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			ts := setup(t)
			defer ts.teardown()
			wireVerification(ts)
			ctx := control.WithPrincipal(ts.ctx, control.Principal{ControllerID: "c", Role: tc.role})

			var command commands.Command
			require.NoError(t, json.Unmarshal([]byte(`{"command":"displayPlaylist","request":`+tc.request+`}`), &command))
			ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).DoAndReturn(func(b []byte, v any) error {
				assert.Equal(t, doc, b, "decoded from the exact document bytes")
				*(v.(**dp1.Playlist)) = inlineTyped("gz-1")
				return nil
			}).Times(1)
			ts.mockDP1.EXPECT().
				ResolveSeriesCastPlan(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(passthroughCastPlan).
				AnyTimes()
			ts.mockCDP.EXPECT().Send(mocks.METHOD_EVALUATE, gomock.Any()).DoAndReturn(func(_ string, params any) (any, error) {
				forwarded, err := json.Marshal(params)
				require.NoError(t, err)
				assert.NotContains(t, string(forwarded), "dp1_call_gz", "compressed member forwarded to the player")
				return playerOkResponse(), nil
			}).Times(1)
			ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

			result, err := ts.handler.Process(ctx, command)

			require.NoError(t, err)
			assert.Equal(t, "valid", replyMessage(t, result)["signatureStatus"])
		})
	}
}

// A plaintext request never reaches the inflater: the compressed form is for
// sealed requests only. The mocks carry no expectations, so any work past
// the refusal fails the test.
func TestCommandHandler_Process_InlineGz_PlaintextRefused(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	var command commands.Command
	require.NoError(t, json.Unmarshal([]byte(`{"command":"displayPlaylist","request":{"dp1_call_gz":"`+gzipB64(t, []byte(`{"items":[]}`))+`"}}`), &command))

	_, err := ts.handler.Process(context.Background(), command)

	require.ErrorIs(t, err, dp1.ErrInlineGzip)
}
