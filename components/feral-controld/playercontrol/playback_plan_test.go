package playercontrol

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
)

func TestCompiledPlanBindsOriginalAndSlots(t *testing.T) {
	cmd := cast()
	cmd.Original = &commands.OriginalDocument{ID: "published", SHA256: strings.Repeat("a", 64), Verification: "valid"}
	cmd.OfflineCapsuleID = strings.Repeat("b", 64)
	const source = "https://example.org/repeated"
	cmd.Arguments["dp1_call"] = map[string]any{
		"id": "hydrated", "title": "Show", "ffPlanV1": "publisher",
		"defaults": map[string]any{"duration": 30, "display": map[string]any{"userOverrides": false, "scaling": "fit"}},
		"items": []any{
			map[string]any{"source": source, "title": "First", "displayAt": "2025-01-01T00:00:00Z", "duration": 0, "ffWorkV1": "publisher", "override": map[string]any{"duration": 13}},
			map[string]any{"source": source, "title": "Second", "override": map[string]any{"duration": 17, "display": map[string]any{"userOverrides": map[string]any{"margin": true}}}},
			map[string]any{"source": source, "title": "Third"},
		},
	}
	for _, refresh := range []bool{false, true} {
		cmd.Arguments["refresh"] = refresh
		method, params, err := castOperation(cmd)
		require.NoError(t, err)
		require.Equal(t, []any{int64(1735689600000), nil, nil}, params["activationTimes"])
		var items []any
		if refresh {
			require.Equal(t, "playback.update", method)
			items = params["items"].([]any)
		} else {
			require.Equal(t, "playback.replace", method)
			playlist := params["playlist"].(map[string]any)
			require.NotContains(t, playlist, "ffPlanV1")
			items = playlist["items"].([]any)
		}
		for _, raw := range items {
			item := raw.(map[string]any)
			require.NotContains(t, item, "ffWorkV1")
			require.Equal(t, cmd.OfflineCapsuleID, item["ffCapsuleId"])
		}
		wire, err := json.Marshal(params["playbackPlan"])
		require.NoError(t, err)
		require.JSONEq(t, `{"version":1,"exhibition":"Show","qrUrl":"",
  "original":{"id":"published","sha256":"`+cmd.Original.SHA256+`","verification":"valid"},
  "items":[
  {"title":"First","artists":"","showExhibition":true,"duration":0,"display":{"userOverrides":false,"scaling":"fit"}},
  {"title":"Second","artists":"","showExhibition":true,"duration":17,"display":{"userOverrides":false,"scaling":"fit","overridePermissions":{"margin":true}}},
  {"title":"Third","artists":"","showExhibition":true,"duration":30,"display":{"userOverrides":false,"scaling":"fit"}}]}`, string(wire))
	}
}
