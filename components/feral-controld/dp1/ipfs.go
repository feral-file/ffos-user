package dp1

import (
	"sync/atomic"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// gatewayLinksOff is set when the ipfs reader is disabled. A process-wide value
// because sources are mapped while a playlist is decoded, where nothing can be
// passed in.
var gatewayLinksOff atomic.Bool

// SetReadGatewayLinks chooses whether a gateway link naming a CID is read by the
// device like an ipfs:// source. On unless the reader is disabled; set once at
// startup.
func SetReadGatewayLinks(on bool) { gatewayLinksOff.Store(!on) }

// IPFSSource returns the device-local source for an ipfs:// source, and for a
// gateway link naming a CID, or source unchanged.
func IPFSSource(source string) string {
	if r, ok := parseIPFSURI(source); ok {
		return r.SourceURL()
	}
	return source
}

func parseIPFSURI(s string) (contentpath.IPFSRef, bool) {
	if r, ok := contentpath.ParseIPFS(s); ok {
		return r, true
	}
	if gatewayLinksOff.Load() {
		return contentpath.IPFSRef{}, false
	}
	return contentpath.ParseGatewayIPFS(s)
}

// SameIPFSWork reports whether a and b name the same work, raw or
// device-local.
func SameIPFSWork(a, b string) bool {
	ra, okA := parseIPFSOrDeviceSource(a)
	rb, okB := parseIPFSOrDeviceSource(b)
	return okA && okB && ra == rb
}

func parseIPFSOrDeviceSource(s string) (contentpath.IPFSRef, bool) {
	if r, ok := contentpath.ParseIPFSSourceURL(s); ok {
		return r, true
	}
	return parseIPFSURI(s)
}
