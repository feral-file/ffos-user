package playercontrol

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Compare the serialized contract independently of the Go types. Even an absent
// heading or QR must travel as an explicit empty string.
func checkTitleCards(t *testing.T, playlist map[string]any, want string) {
	t.Helper()
	before, err := json.Marshal(playlist)
	require.NoError(t, err)
	wire, err := json.Marshal(resolveTitleCards(playlist))
	require.NoError(t, err)
	require.JSONEq(t, want, string(wire))
	after, err := json.Marshal(playlist)
	require.NoError(t, err)
	require.Equal(t, before, after, "resolving cards must preserve the admitted document")
}

func TestTitleCardsSingleWork(t *testing.T) {
	// Mirror the #517 raster cases in feral-display/tests/device_ui_test.cpp.
	const linked = `{"version":1,"exhibition":"Living Code","qrUrl":"https://example.org/episode?x=1&y=2","items":[{"title":"Transparent Grit","artists":"Dmitri Cherniak","showExhibition":true}]}`
	const plain = `{"version":1,"exhibition":"","qrUrl":"","items":[{"title":"Transparent Grit","artists":"Dmitri Cherniak","showExhibition":false}]}`
	for _, tc := range []struct {
		name, fields, want string
	}{
		{"named curator", `{"curators":[{"name":"Casey Reas"}]}`, linked},
		{"structured note", `{"note":{"text":"An authored opening note"}}`, linked},
		{"legacy curator", `{"curator":"Feral File"}`, linked},
		{"legacy note", `{"note":"Opening note"}`, linked},
		{"ordinary", `{}`, plain},
		{"partner and blank curator", `{"curators":[{"role":"partner","name":"Partner"},{"name":" \u00a0 "}]}`, plain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var playlist map[string]any
			require.NoError(t, json.Unmarshal([]byte(tc.fields), &playlist))
			playlist["title"] = "Living Code"
			playlist["items"] = []any{map[string]any{
				"title": "Transparent Grit", "metadata": map[string]any{"artists": []any{"Dmitri Cherniak"}},
			}}
			if tc.want == linked {
				playlist["links"] = []any{
					map[string]any{"url": "mailto:test@example.org"},
					map[string]any{"url": "https://example.org/" + strings.Repeat("a", 513)},
					map[string]any{"url": "https://example.org/\x00hidden"},
					map[string]any{"url": "https://example.org/#bad\x00link"},
					map[string]any{"url": " https://example.org/episode?x=1&y=2 "},
					map[string]any{"url": "https://other.example/"},
				}
			}
			checkTitleCards(t, playlist, tc.want)
		})
	}
}

func TestTitleCardsScheduledWork(t *testing.T) {
	playlist := map[string]any{
		"title": " Living Code ",
		"items": []any{map[string]any{"title": "Transparent Grit", "displayAt": "2026-11-26T00:00:00Z"}},
	}
	checkTitleCards(t, playlist, `{"version":1,"exhibition":"Living Code","qrUrl":"","items":[{"title":"Transparent Grit","artists":"","showExhibition":true}]}`)
	playlist["title"] = "\u00a0Transparent Grit "
	checkTitleCards(t, playlist, `{"version":1,"exhibition":"","qrUrl":"","items":[{"title":"Transparent Grit","artists":"","showExhibition":false}]}`)
}

func TestTitleCardsManifestPrecedenceAndOrder(t *testing.T) {
	// The first useful manifest wins as a unit. Only legacy metadata fills
	// individual gaps. Repeated sources must still have distinct cards.
	var playlist map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{
		"title":"Show",
		"items":[
			{"source":"https://example.org/work","title":"Fallback",
			 "resolvedManifest":{"metadata":{"artists":[{"name":"A"},"B"]}},
			 "inlineManifest":{"metadata":{"title":"Ignored"}},
			 "metadata":{"title":"First","artists":["C"]}},
			{"source":"https://example.org/work",
			 "resolvedManifest":{"metadata":{"title":"Second"}},
			 "inlineManifest":{"metadata":{"artists":["Ignored"]}},
			 "metadata":{"artists":[{"name":"D"}]}},
			{"resolvedManifest":{"metadata":{"artists":[{}, ""]}},
			 "inlineManifest":{"metadata":{"title":"Third"}}},
			{}
		]
	}`), &playlist))
	checkTitleCards(t, playlist, `{"version":1,"exhibition":"Show","qrUrl":"","items":[
		{"title":"First","artists":"A, B","showExhibition":true},
		{"title":"Second","artists":"D","showExhibition":true},
		{"title":"Third","artists":"","showExhibition":true},
		{"title":"","artists":"","showExhibition":true}
	]}`)
}

func TestTitleCardsLinkWithoutExhibition(t *testing.T) {
	checkTitleCards(t, map[string]any{
		"links": []any{map[string]any{"url": "https://example.org:99999/"}, map[string]any{"url": "https://example.org:443"}},
		"items": []any{map[string]any{"title": "Work"}},
	}, `{"version":1,"exhibition":"","qrUrl":"https://example.org/","items":[{"title":"Work","artists":"","showExhibition":false}]}`)
}

func TestTitleCardsSharedFieldsAtItemLimit(t *testing.T) {
	items := make([]any, 10000)
	for i := range items {
		items[i] = map[string]any{"title": "Work"}
	}
	heading := strings.Repeat("H", 800)
	link := "https://example.org/" + strings.Repeat("a", 492)
	plan := resolveTitleCards(map[string]any{"items": items, "title": heading, "links": []any{map[string]any{"url": link}}})
	wire, err := json.Marshal(plan)
	require.NoError(t, err)
	require.Len(t, plan.Items, len(items))
	require.Equal(t, 1, strings.Count(string(wire), heading))
	require.Equal(t, 1, strings.Count(string(wire), link))
	t.Logf("card projection alone: %d bytes", len(wire))
}

func TestTitleCardsAdmissionCompatibility(t *testing.T) {
	for _, title := range []string{"bad\x00text", strings.Repeat("x", 33<<10)} {
		params := map[string]any{}
		attachPlaybackPlan(params, map[string]any{"items": []any{map[string]any{"title": title}}}, nil)
		require.NotContains(t, params, "playbackPlan")
	}
	require.Equal(t, "https://example.org/?q=a%20b", cardURL(map[string]any{"links": []any{map[string]any{"url": "https://example.org/?q=a b"}}}))
}
