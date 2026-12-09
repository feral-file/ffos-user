package dp1

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"go.uber.org/zap"
)

func chainIDDoc(dpVersion, contract string) string {
	return `{"dpVersion":"` + dpVersion + `","title":"t","items":[{"source":"https://example.com/a.html",` +
		`"provenance":{"type":"onChain","contract":` + contract + `}}]}`
}

// DP-1 v1.2.0 added provenance.contract.chainId (dp1#69). These rows pin what
// a device accepts across the boundary: every document valid before stays
// playable, chainId is honored under any dpVersion, and a malformed one
// refuses the document. The producer rule (a 1.2.0 evm contract must carry
// chainId) is not the schema's, so a device plays a document that breaks it.
func TestCheckPlayableChainID(t *testing.T) {
	tests := []struct {
		name     string
		doc      string
		playable bool
	}{
		{"legacy 1.1.0 evm contract, no chainId", chainIDDoc("1.1.0", `{"chain":"evm","address":"0xabc","tokenId":"1"}`), true},
		{"legacy 1.0.0 tezos contract, no chainId", chainIDDoc("1.0.0", `{"chain":"tezos","address":"KT1abc","tokenId":"1"}`), true},
		{"1.2.0 evm with chainId", chainIDDoc("1.2.0", `{"chain":"evm","chainId":"eip155:8453","address":"0xabc","tokenId":"1"}`), true},
		{"1.2.0 tezos with chainId", chainIDDoc("1.2.0", `{"chain":"tezos","chainId":"tezos:NetXdQprcVkpaWU","address":"KT1abc","tokenId":"1"}`), true},
		{"1.2.0 other namespace", chainIDDoc("1.2.0", `{"chain":"other","chainId":"solana:5eykt4UsFv8P8NJdTREpY1vzqKqZKvdp","address":"abc"}`), true},
		{"chainId under an older dpVersion", chainIDDoc("1.1.0", `{"chain":"evm","chainId":"eip155:1","address":"0xabc","tokenId":"1"}`), true},
		{"1.2.0 evm without chainId breaks only the producer rule", chainIDDoc("1.2.0", `{"chain":"evm","address":"0xabc","tokenId":"1"}`), true},
		{"case variant ChainID is an unknown member", chainIDDoc("1.2.0", `{"chain":"evm","ChainID":"nonsense","address":"0xabc"}`), true},
		{"tezos:mainnet alias", chainIDDoc("1.2.0", `{"chain":"tezos","chainId":"tezos:mainnet","address":"KT1abc"}`), false},
		{"namespace disagrees with chain", chainIDDoc("1.2.0", `{"chain":"tezos","chainId":"eip155:1","address":"KT1abc"}`), false},
		{"evm reference not a number", chainIDDoc("1.2.0", `{"chain":"evm","chainId":"eip155:mainnet","address":"0xabc"}`), false},
		{"not CAIP-2", chainIDDoc("1.2.0", `{"chain":"evm","chainId":"1","address":"0xabc"}`), false},
		{"chainId without chain", chainIDDoc("1.2.0", `{"chainId":"eip155:1","address":"0xabc"}`), false},
		{"chainId under bitmark", chainIDDoc("1.2.0", `{"chain":"bitmark","chainId":"bip122:000000000019d6689c085ae165831e93","address":"abc"}`), false},
		{"malformed chainId under an older dpVersion", chainIDDoc("1.1.0", `{"chain":"evm","chainId":"1","address":"0xabc"}`), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckPlayable(zap.NewNop(), "test", []byte(tt.doc))
			if tt.playable {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			var schema *SchemaError
			if !errors.As(err, &schema) {
				t.Fatalf("want a schema refusal, got %v", err)
			}
			if !slices.ContainsFunc(schema.Locations, func(l string) bool {
				return strings.HasPrefix(l, "/items/0/provenance/contract")
			}) {
				t.Errorf("want a pointer under the contract, got %v", schema.Locations)
			}
		})
	}
}

// A catalog edition or indexer item with a malformed chainId is dropped on its
// own (checkItem), like any other non-conforming item.
func TestCheckItemChainID(t *testing.T) {
	good := `{"source":"https://example.com/a.html","provenance":{"type":"onChain","contract":{"chain":"evm","chainId":"eip155:10","address":"0xabc","tokenId":"1"}}}`
	bad := strings.Replace(good, "eip155:10", "eip155:optimism", 1)
	if err := checkItem([]byte(good)); err != nil {
		t.Errorf("item with a chainId refused: %v", err)
	}
	if err := checkItem([]byte(bad)); err == nil {
		t.Error("item with a malformed chainId accepted")
	}
}

// Before dp1-go v0.10.0 the typed item had no field for chainId, so every
// path that decodes and re-encodes a playlist (the offline record, the
// display request rebuilt for a series mode, what the player is sent) lost
// the network the signer named.
func TestPlaylistKeepsChainIDOnReemit(t *testing.T) {
	doc := `{"dpVersion":"1.2.0","title":"t","items":[{"source":"https://example.com/a.html","provenance":{"type":"seriesRegistry",` +
		`"contract":{"chain":"evm","chainId":"eip155:8453","address":"0xabc","seriesId":"7"},` +
		`"dependencies":[{"chain":"evm","chainId":"eip155:1","uri":"eth://0xdef"}]}}]}`
	var p Playlist
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"chainId":"eip155:8453"`, `"chainId":"eip155:1"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("%s lost on re-emit: %s", want, out)
		}
	}
}

// An absent chainId stays absent: nothing on the device may fill in a network
// the document does not name (DP-1 §6, the legacy rule).
func TestPlaylistInventsNoChainID(t *testing.T) {
	var p Playlist
	if err := json.Unmarshal([]byte(chainIDDoc("1.1.0", `{"chain":"evm","address":"0xabc","tokenId":"1"}`)), &p); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(out)), "chainid") {
		t.Errorf("a chainId was invented: %s", out)
	}
}

// One address can hold a different contract on each EVM network, so the
// network is part of a series' identity when the document names it. A
// document that names none keys exactly as it did before chainId existed.
func TestSeriesGroupKeyTellsNetworksApart(t *testing.T) {
	seriesID := dp1playlist.SeriesID("7")
	item := func(chainID string) dp1playlist.PlaylistItem {
		return dp1playlist.PlaylistItem{Provenance: &dp1playlist.ProvenanceBlock{
			Type:     dp1playlist.ProvenanceSeriesRegistry,
			Contract: &dp1playlist.ProvenanceContract{Chain: "evm", ChainID: chainID, Address: "0xabc", SeriesID: &seriesID},
		}}
	}
	base, _ := seriesGroupKey(item("eip155:8453"))
	mainnet, _ := seriesGroupKey(item("eip155:1"))
	legacy, ok := seriesGroupKey(item(""))
	if base == mainnet {
		t.Error("two networks share one series key")
	}
	if !ok || legacy != (SeriesGroupKey{Chain: "evm", Address: "0xabc", SeriesID: "7"}) {
		t.Errorf("legacy key changed or gained a network: %+v", legacy)
	}
}

// chainId names the token's network, not where its files are: a token on
// Ethereum with its source in the Base onchfs contract is ordinary. So the
// onchfs lookup stays on the chain family whatever chainId says.
func TestOnchfsItemSourceIgnoresChainID(t *testing.T) {
	const root = "c63388c59ccdd92c0f9e951b126a21b196430985260a8e0a9b1193a655c67128"
	item := func(chain, chainID string) dp1playlist.PlaylistItem {
		return dp1playlist.PlaylistItem{Source: "onchfs://" + root, Provenance: &dp1playlist.ProvenanceBlock{
			Type: dp1playlist.ProvenanceOnChain, Contract: &dp1playlist.ProvenanceContract{Chain: chain, ChainID: chainID},
		}}
	}
	for _, chainID := range []string{"eip155:1", "eip155:8453", "eip155:42161"} {
		if got, want := onchfsItemSource(item("evm", chainID)), onchfsItemSource(item("evm", "")); got != want {
			t.Errorf("chainId %s moved the source: %s, want %s", chainID, got, want)
		}
	}
	if got, want := onchfsItemSource(item("tezos", "tezos:NetXdQprcVkpaWU")), onchfsItemSource(item("tezos", "")); got != want {
		t.Errorf("tezos chainId moved the source: %s, want %s", got, want)
	}
}
