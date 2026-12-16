package offlinecache

import (
	"fmt"
	"time"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/ipfs"
	"github.com/feral-file/ffos-user/components/feral-controld/onchfs"
)

// ipfsResources is the ipfs half of the device-local materializer: a verified
// tree is stored the way an onchfs one is (treeResources).
func ipfsResources(r contentpath.IPFSRef, source string, tree *onchfs.Tree, freshUntil time.Time) ([]Resource, map[string][]byte, error) {
	resources, blobs, ok := treeResources(r.Origin(), r.Path, source, tree, freshUntil)
	if !ok {
		return nil, nil, fmt.Errorf("%w: the tree has no %q to open", ipfs.ErrNotFound, entryFile(r.Path))
	}
	return resources, blobs, nil
}
