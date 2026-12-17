package contentpath

import (
	"net/url"
	"strings"
)

// IPFS works. The address is the hash of the content, so it is all the device
// needs: the node (feral-ipfs) finds who holds the content and checks every
// block, and the offline store serves the result (feral-file#3599).
//
// A playlist may spell the address three ways, and the host in the last two
// is ignored: it names where one copy was served, not what the work is.
//
//	ipfs://<cid>/<path>?<query>
//	https://<any host>/ipfs/<cid>/<path>?<query>
//	https://<cid>.ipfs.<any host>/<path>?<query>
//
// All of them map to one device-local source:
//
//	https://<cid, v1 base32>.ipfs.invalid/<path>?<query>
//
//   - One origin per CID, so one work's storage is never another's.
//   - `.invalid` never resolves (RFC 6761): a file the store does not hold
//     fails at once and reaches no network.
//   - The query is carried byte for byte: fxhash works read their seed there.
//
// Unlike onchfs and web3, an item keeps its own source. The app matches works,
// and the store files downloads, by that string. The device-local source
// travels beside it (playercontrol, "ffLocalSource").

// IPFSHostSuffix ends every device-local IPFS source host.
const IPFSHostSuffix = ".ipfs.invalid"

// maxHostLabel is the longest label a host name may hold. A sha2-256 CID
// takes 59 characters; a CID over a longer digest has no host and is refused.
const maxHostLabel = 63

// IPFSRef is one parsed IPFS reference.
type IPFSRef struct {
	CID string // CIDv1, lower-case base32
	// Path is the escaped path under the CID, without a leading slash; ""
	// is the CID itself.
	Path        string
	Query       string
	HasQuery    bool
	Fragment    string
	HasFragment bool
}

// ParseIPFS parses any of the spellings above. ok is false for anything else,
// for a path that leaves the CID, and for an address that does not survive
// the trip through its device-local source: nothing would then recognize the
// source as ours (see roundTrips in web3.go for what that costs).
func ParseIPFS(raw string) (IPFSRef, bool) {
	scheme, rest, found := strings.Cut(raw, "://")
	if !found {
		return IPFSRef{}, false
	}
	var r IPFSRef
	rest, r.Fragment, r.HasFragment = strings.Cut(rest, "#")
	rest, r.Query, r.HasQuery = strings.Cut(rest, "?")
	var cid, path string
	switch strings.ToLower(scheme) {
	case "ipfs":
		var ok bool
		// Prefixed, this is a gateway path, so `ipfs://ipfs/<cid>` and
		// doubled slashes collapse the same way they do there.
		if cid, path, ok = IPFS("/ipfs/" + rest); !ok {
			return IPFSRef{}, false
		}
	case "http", "https":
		authority, after, _ := strings.Cut(rest, "/")
		if authority == "" || strings.Contains(authority, "@") {
			return IPFSRef{}, false
		}
		// The host first: under <cid>.ipfs.<host> the whole path is inside
		// that CID, even one that itself begins /ipfs/<another cid>.
		label, parent, _ := strings.Cut(strings.ToLower(authority), ".")
		if strings.HasPrefix(parent, "ipfs.") && IsCID(label) {
			cid, path = label, "/"+after
			break
		}
		var ok bool
		if cid, path, ok = IPFS("/" + after); !ok {
			return IPFSRef{}, false
		}
	default:
		return IPFSRef{}, false
	}
	canonical, ok := CanonicalCID(cid)
	if !ok || len(canonical) > maxHostLabel {
		return IPFSRef{}, false
	}
	r.CID = canonical
	path = strings.TrimPrefix(path, "/")
	if !cleanTreePath(path) {
		return IPFSRef{}, false
	}
	r.Path = canonicalWeb3Path(path)
	back, ok := ParseIPFSSourceURL(r.SourceURL())
	return r, ok && back == r
}

// IPFSLocalSource returns the device-local source for an IPFS work in any
// spelling, or ok false when the device does not read the source itself.
//
// A streaming playlist (HLS, DASH) is left out: its player opens the segment
// files by address while it runs, and the store serves a media work as one
// file.
func IPFSLocalSource(raw string) (string, bool) {
	r, ok := ParseIPFS(raw)
	if !ok {
		return "", false
	}
	p := strings.ToLower(r.Path)
	if strings.HasSuffix(p, ".m3u8") || strings.HasSuffix(p, ".mpd") {
		return "", false
	}
	return r.SourceURL(), true
}

// Origin is the work's origin on the device, "https://<host>".
func (r IPFSRef) Origin() string { return "https://" + r.CID + IPFSHostSuffix }

// SourceURL is the device-local https URL the player loads for r.
func (r IPFSRef) SourceURL() string {
	var b strings.Builder
	b.WriteString(r.Origin())
	b.WriteByte('/')
	b.WriteString(r.Path)
	if r.HasQuery {
		b.WriteByte('?')
		b.WriteString(r.Query)
	}
	if r.HasFragment {
		b.WriteByte('#')
		b.WriteString(r.Fragment)
	}
	return b.String()
}

// ParseIPFSSourceURL is SourceURL's inverse and accepts only the exact shape
// it builds.
func ParseIPFSSourceURL(raw string) (IPFSRef, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" {
		return IPFSRef{}, false
	}
	cid, ok := strings.CutSuffix(u.Host, IPFSHostSuffix)
	if !ok {
		return IPFSRef{}, false
	}
	if canonical, ok := CanonicalCID(cid); !ok || canonical != cid {
		return IPFSRef{}, false
	}
	p := strings.TrimPrefix(u.EscapedPath(), "/")
	if !cleanTreePath(p) {
		return IPFSRef{}, false
	}
	r := IPFSRef{CID: cid, Path: p, Query: u.RawQuery, HasQuery: u.ForceQuery || u.RawQuery != ""}
	_, r.Fragment, r.HasFragment = strings.Cut(raw, "#")
	return r, true
}

// IsIPFSSourceURL reports whether raw is a device-local IPFS source URL.
func IsIPFSSourceURL(raw string) bool {
	_, ok := ParseIPFSSourceURL(raw)
	return ok
}
