//go:build arweave_live

package arweave

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// Live probe, not part of the normal test run: it dials real nodes.
//
//	ARWEAVE_LIVE_TX=<id>[,<id>…] ARWEAVE_LIVE_NODES=https://arweave.net[,…] \
//	  go test -tags arweave_live -run TestLive -v ./arweave
func TestLive(t *testing.T) {
	ids := strings.Split(os.Getenv("ARWEAVE_LIVE_TX"), ",")
	nodes := strings.Split(os.Getenv("ARWEAVE_LIVE_NODES"), ",")
	for _, node := range nodes {
		for _, id := range ids {
			r := NewResolver([]string{node}, nil, nil)
			start := time.Now()
			w, err := r.Resolve(context.Background(), Request{TxID: id})
			if err != nil {
				t.Logf("%-28s %s FAIL after %v: %v", node, id, time.Since(start).Round(time.Millisecond), err)
				continue
			}
			t.Logf("%-28s %s OK %d bytes %s in %v", node, id, len(w.Body), w.ContentType, time.Since(start).Round(time.Millisecond))
		}
	}
}
