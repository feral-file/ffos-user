// Package ipfs reads a work named by `ipfs://<cid>[/<path>]` and verifies every
// byte against the CID.
//
// # What the device checks, and what that proves
//
// A CID is the hash of a block. A file or directory is a tree of blocks in
// which each parent names its children by CID (UnixFS over dag-pb, or raw
// leaves). The reader asks a gateway for the blocks as a CAR stream
// (`?format=car&dag-scope=all`), hashes every block itself, and then walks the
// tree from the CID it was given. A block it did not hash to the wanted digest
// is never used, so a gateway can withhold or fail but cannot substitute.
//
// Unlike ar:// there is no signature and nothing about who published: the CID
// is the content, and the check is complete. What it says nothing about is
// availability.
//
// # What it refuses
//
//   - hashes other than sha2-256 (and identity), codecs other than raw and
//     dag-pb;
//   - symlinks and UnixFS types other than file, raw, directory and HAMT shard;
//   - directory entry names that are empty, ".", "..", or contain "/";
//   - works over Limits (bytes, files), which are this device's own limits.
package ipfs

import (
	"errors"
	"mime"
	"net/http"
	"path"
	"strings"
)

// Errors a read ends with. ErrNotFound, ErrTooLarge and ErrUnsupported are
// answers about the work; the rest are failures of a gateway.
var (
	ErrNotFound    = errors.New("ipfs: nothing at that path")
	ErrTooLarge    = errors.New("ipfs: work is too large")
	ErrUnsupported = errors.New("ipfs: unsupported content")
	// ErrIncomplete means a gateway's answer does not contain, under the right
	// hashes, the blocks the walk needs.
	ErrIncomplete = errors.New("ipfs: a block is missing or does not verify")
)

// Limits bounds one work. They are not protocol limits.
type Limits struct {
	// Bytes is the most file bytes a work may hold, summed over its files.
	Bytes int64
	// Files is the most files a directory work may hold.
	Files int
}

// DefaultLimits covers every work in the sample exhibition measured on
// 2026-12-16 (largest: a 240 MB directory). A work is read to disk, where it
// takes about three times its size until the read is stored.
var DefaultLimits = Limits{Bytes: 1 << 30, Files: 2000}

// contentType names a file's type. UnixFS records none, so it comes from the
// file name, else from the first bytes, as a gateway would do.
func contentType(name string, data []byte) string {
	switch ext := strings.ToLower(path.Ext(name)); ext {
	case ".glb":
		return "model/gltf-binary"
	case ".gltf":
		return "model/gltf+json"
	case "":
	default:
		if t := mime.TypeByExtension(ext); t != "" {
			return t
		}
	}
	head := string(data[:min(len(data), 512)])
	switch {
	case strings.HasPrefix(head, "glTF"):
		return "model/gltf-binary"
	case len(head) >= 12 && head[4:12] == "ftypqt  ":
		return "video/quicktime"
	}
	trimmed := strings.TrimSpace(head)
	if strings.HasPrefix(trimmed, "<svg") || (strings.HasPrefix(trimmed, "<?xml") && strings.Contains(head, "<svg")) {
		return "image/svg+xml"
	}
	return http.DetectContentType(data)
}
