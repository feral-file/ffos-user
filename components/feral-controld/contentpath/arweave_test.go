package contentpath_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

const arTx = "wbxjJ0Efy1maLoecZbJrZ20cGcunBHsZcBUXDDtIL0Y"

func TestParseArweaveAcceptsATransactionID(t *testing.T) {
	for raw, want := range map[string]contentpath.ArweaveTx{
		"ar://" + arTx:              {TxID: arTx},
		"AR://" + arTx + "/":        {TxID: arTx}, // scheme is case-insensitive; one trailing slash is the same work
		"ar://" + arTx + "?seed=1":  {TxID: arTx, Query: "seed=1", HasQuery: true},
		"ar://" + arTx + "#frag":    {TxID: arTx, Fragment: "frag", HasFragment: true},
		"ar://" + arTx + "?a=b&c#x": {TxID: arTx, Query: "a=b&c", HasQuery: true, Fragment: "x", HasFragment: true},
		"ar://" + arTx + "?":        {TxID: arTx, HasQuery: true},
	} {
		got, ok := contentpath.ParseArweave(raw)
		require.True(t, ok, raw)
		assert.Equal(t, want, got, raw)
	}
}

func TestParseArweaveRefusesWhatItCannotVerify(t *testing.T) {
	for name, raw := range map[string]string{
		"manifest path":       "ar://" + arTx + "/index.html",
		"manifest root path":  "ar://" + arTx + "/a/b",
		"ArNS name":           "ar://ardrive",
		"short id":            "ar://" + arTx[:42],
		"long id":             "ar://" + arTx + "A",
		"not base64url":       "ar://" + strings.Repeat("!", 43),
		"non-canonical tail":  "ar://" + arTx[:42] + "x", // last char carries stray bits
		"empty":               "ar://",
		"other scheme":        "ipfs://" + arTx,
		"gateway URL":         "https://arweave.net/" + arTx,
		"userinfo look-alike": "ar://x@" + arTx,
	} {
		_, ok := contentpath.ParseArweave(raw)
		assert.False(t, ok, name)
	}
}

func TestArweaveSourceURLRoundTrips(t *testing.T) {
	for _, raw := range []string{"ar://" + arTx, "ar://" + arTx + "?seed=7&x=%20", "ar://" + arTx + "#f", "ar://" + arTx + "?q#f", "ar://" + arTx + "?"} {
		a, ok := contentpath.ParseArweave(raw)
		require.True(t, ok, raw)
		src := a.SourceURL()
		assert.True(t, strings.HasSuffix(strings.SplitN(strings.TrimPrefix(src, "https://"), "/", 2)[0], contentpath.ArweaveHostSuffix), src)
		back, ok := contentpath.ParseArweaveSourceURL(src)
		require.True(t, ok, src)
		assert.Equal(t, a, back, src)
		assert.True(t, contentpath.IsArweaveSourceURL(src))
		assert.Equal(t, contentpath.SchemeArweave, contentpath.DeviceLocalSourceScheme(src))
	}
	a, _ := contentpath.ParseArweave("ar://" + arTx)
	assert.Equal(t, "https://yg6ggj2bd7fvtgroq6oglmtlm5wrygolu4chwglqculqyo2if5da.arweave.invalid/", a.SourceURL())
	assert.Equal(t, "ar://"+arTx, a.URI())
}

func TestParseArweaveSourceURLRefusesLookAlikes(t *testing.T) {
	host := "yg6ggj2bd7fvtgroq6oglmtlm5wrygolu4chwglqculqyo2if5da.arweave.invalid"
	for name, raw := range map[string]string{
		"a path":            "https://" + host + "/x",
		"a port":            "https://" + host + ":8080/",
		"userinfo":          "https://u@" + host + "/",
		"http":              "http://" + host + "/",
		"wrong suffix":      "https://yg6ggj2bd7fvtgroq6oglmtlm5wrygolu4chwglqculqyo2if5da.arweave.net/",
		"short label":       "https://yg6ggj2bd7fvtgroq6oglmtlm5wrygolu4chwglqculqyo2if5.arweave.invalid/",
		"extra label":       "https://eth." + host + "/",
		"onchfs look-alike": "https://yg6ggj2bd7fvtgroq6oglmtlm5wrygolu4chwglqculqyo2if5da.onchfs.invalid/",
	} {
		assert.False(t, contentpath.IsArweaveSourceURL(raw), name)
	}
	// Chromium lower-cases the host; base32 is case-insensitive.
	assert.True(t, contentpath.IsArweaveSourceURL("https://"+strings.ToUpper(host)+"/"))
}
