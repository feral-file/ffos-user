package offlinecache

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/ipfs"
)

// ipfsResources is the ipfs half of the device-local materializer: a verified
// tree is stored the way an onchfs one is (treeResources).
func ipfsResources(r contentpath.IPFSRef, source string, tree *ipfs.Tree, freshUntil time.Time) ([]Resource, blobSet, error) {
	files := make(map[string]treeFile, len(tree.Files))
	for p, f := range tree.Files {
		name := f.Path
		files[p] = treeFile{sha: f.SHA256, contentType: f.ContentType, blob: func() (io.ReadCloser, error) { return os.Open(name) }} // #nosec G304 -- a temp file the reader made
	}
	resources, blobs, ok := treeResources(r.Origin(), r.Path, source, files, freshUntil)
	if !ok {
		return nil, nil, fmt.Errorf("%w: the tree has no %q to open", ipfs.ErrNotFound, entryFile(r.Path))
	}
	return resources, blobs, nil
}
