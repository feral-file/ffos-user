//go:build ipfs_live

package ipfs

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// Reads real works: IPFS_LIVE_URIS="ipfs://… ipfs://…" go test -tags ipfs_live
func TestLive(t *testing.T) {
	r := NewResolver(nil, t.TempDir(), 0, nil)
	if g := os.Getenv("IPFS_LIVE_GATEWAYS"); g != "" {
		r = NewResolver(strings.Fields(g), t.TempDir(), 0, nil)
	}
	for _, uri := range strings.Fields(os.Getenv("IPFS_LIVE_URIS")) {
		ref, ok := contentpath.ParseIPFS(uri)
		if !ok {
			t.Logf("RESULT unparsed %s", uri)
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		start := time.Now()
		tree, err := r.Resolve(ctx, Request{CID: ref.CID(), CIDString: ref.Label, Path: ref.Path})
		cancel()
		if err != nil {
			t.Logf("RESULT fail %.1fs %s: %v", time.Since(start).Seconds(), uri, err)
			continue
		}
		total := 0
		types := map[string]int{}
		for _, f := range tree.Files {
			total += int(f.Size)
			types[f.ContentType]++
		}
		t.Logf("RESULT ok %.1fs files=%d bytes=%d types=%v %s", time.Since(start).Seconds(), len(tree.Files), total, types, uri)
		tree.Close()
	}
}
