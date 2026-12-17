package ipfs

import (
	"os"
	"strings"
	"testing"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// TestLive reads real works through a real node: FF_IPFS_SOCKET is its API
// socket and FF_IPFS_WORKS a space-separated list of sources. Skipped without
// them.
func TestLive(t *testing.T) {
	socket, works := os.Getenv("FF_IPFS_SOCKET"), os.Getenv("FF_IPFS_WORKS")
	if socket == "" || works == "" {
		t.Skip("set FF_IPFS_SOCKET and FF_IPFS_WORKS")
	}
	r := NewReader(socket, DefaultLimits)
	for _, source := range strings.Fields(works) {
		ref, ok := contentpath.ParseIPFS(source)
		if !ok {
			t.Errorf("not an IPFS work: %s", source)
			continue
		}
		tree, err := r.Fetch(t.Context(), ref, t.TempDir())
		if err != nil {
			t.Errorf("%s: %v", source, err)
			continue
		}
		n := 0
		for p, f := range tree.Files {
			if n++; n <= 6 {
				t.Logf("%s: %q %d bytes %s", source, p, f.Size, f.ContentType)
			}
		}
	}
}
