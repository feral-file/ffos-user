package dp1

import (
	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// IPFSSource returns the device-local source for an ipfs:// source, or source
// unchanged when it is not one. A gateway link is not one: it keeps being
// loaded from its gateway.
func IPFSSource(source string) string {
	if r, ok := contentpath.ParseIPFS(source); ok {
		return r.SourceURL()
	}
	return source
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
	return contentpath.ParseIPFS(s)
}
