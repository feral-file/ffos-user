package contentpath

import (
	"net/url"
	"strings"
)

// ipfs:// names a file or directory by CID, optionally with a path under it:
//
//	ipfs://<cid>[/<path>][?<query>][#<fragment>]
//
// `ipfs://ipfs/<cid>`, a common tokenURI mistake, is read the same. As for the
// other device-local schemes the kiosk loads http(s) only, so a work is given
// a source whose host is the CID (as CIDv1 base32, the form subdomain gateways
// use):
//
//	https://<cid>.ipfs.invalid/<path>?<query>#<fragment>
//
// A CID too long for one DNS label is refused (sha2-512 and the like, which the
// reader does not verify either). A gateway link names the same work by its CID
// (ParseGatewayIPFS).

// IPFSHostSuffix ends every device-local ipfs source host.
const IPFSHostSuffix = ".ipfs.invalid"

const ipfsScheme = "ipfs://"

const maxDNSLabel = 63

// IPFSRef is one parsed ipfs:// reference.
type IPFSRef struct {
	// Label is the CID as CIDv1 base32 ("b…"), lower case.
	Label string
	// Path is decoded, without the leading slash; a trailing slash is kept,
	// since relative URLs depend on it.
	Path        string
	Query       string
	HasQuery    bool
	Fragment    string
	HasFragment bool
}

// CID is the binary CIDv1.
func (r IPFSRef) CID() []byte {
	raw, _ := DecodeCID(r.Label)
	return raw
}

// ParseIPFS parses an ipfs:// URI.
func ParseIPFS(raw string) (IPFSRef, bool) {
	if len(raw) < len(ipfsScheme) || !strings.EqualFold(raw[:len(ipfsScheme)], ipfsScheme) {
		return IPFSRef{}, false
	}
	var r IPFSRef
	rest := raw[len(ipfsScheme):]
	rest, r.Fragment, r.HasFragment = strings.Cut(rest, "#")
	rest, r.Query, r.HasQuery = strings.Cut(rest, "?")
	rest = strings.TrimPrefix(rest, "ipfs/")
	id, p, _ := strings.Cut(rest, "/")
	bin, ok := DecodeCID(id)
	if !ok {
		return IPFSRef{}, false
	}
	r.Label = "b" + base32Lower.EncodeToString(bin)
	decoded, err := url.PathUnescape(p)
	if len(r.Label) > maxDNSLabel || err != nil || !cleanPath(decoded) {
		return IPFSRef{}, false
	}
	r.Path = decoded
	if back, ok := ParseIPFSSourceURL(r.SourceURL()); !ok || back != r {
		return IPFSRef{}, false
	}
	return r, true
}

// ParseGatewayIPFS reads an http(s) link that names a work by CID on some host,
// in either gateway form:
//
//	https://<any host>/ipfs/<cid>[/<path>]
//	https://<cid>.ipfs.<any host>[/<path>]
//
// The host is ignored: the CID is the work. Query and fragment are kept byte for
// byte (fxhash works read their seed from the query). A `.invalid` host is
// already device-local and is not a gateway.
func ParseGatewayIPFS(raw string) (IPFSRef, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Opaque != "" {
		return IPFSRef{}, false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.HasSuffix(host, ".invalid") {
		return IPFSRef{}, false
	}
	var id, rest string
	if label, gateway, ok := strings.Cut(host, ".ipfs."); ok && gateway != "" && IsCID(label) {
		id, rest = label, u.EscapedPath()
	} else if id, rest, ok = IPFS(u.EscapedPath()); !ok {
		return IPFSRef{}, false
	}
	s := ipfsScheme + id + rest
	if _, after, found := strings.Cut(raw, "?"); found && !strings.Contains(raw[:len(raw)-len(after)], "#") {
		s += "?" + after
	} else if _, frag, found := strings.Cut(raw, "#"); found {
		s += "#" + frag
	}
	return ParseIPFS(s)
}

// cleanPath refuses empty and dot segments; a single trailing slash is fine.
func cleanPath(p string) bool {
	if p == "" {
		return true
	}
	for _, s := range strings.Split(strings.TrimSuffix(p, "/"), "/") {
		if s == "" || s == "." || s == ".." {
			return false
		}
	}
	return true
}

// SourceURL is the device-local https source for this work.
func (r IPFSRef) SourceURL() string {
	var b strings.Builder
	b.WriteString("https://" + r.Label + IPFSHostSuffix)
	b.WriteString((&url.URL{Path: "/" + r.Path}).EscapedPath())
	if r.HasQuery {
		b.WriteString("?" + r.Query)
	}
	if r.HasFragment {
		b.WriteString("#" + r.Fragment)
	}
	return b.String()
}

// Origin is the scheme and host of SourceURL.
func (r IPFSRef) Origin() string { return "https://" + r.Label + IPFSHostSuffix }

// ParseIPFSSourceURL is ParseIPFS's inverse.
func ParseIPFSSourceURL(raw string) (IPFSRef, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Opaque != "" {
		return IPFSRef{}, false
	}
	label, ok := strings.CutSuffix(strings.ToLower(u.Host), IPFSHostSuffix)
	if !ok || len(label) > maxDNSLabel {
		return IPFSRef{}, false
	}
	bin, ok := DecodeCID(label)
	if !ok || label != "b"+base32Lower.EncodeToString(bin) {
		return IPFSRef{}, false
	}
	r := IPFSRef{Label: label, Path: strings.TrimPrefix(u.Path, "/")}
	if !cleanPath(r.Path) {
		return IPFSRef{}, false
	}
	r.Query, r.HasQuery = u.RawQuery, u.ForceQuery || u.RawQuery != ""
	_, r.Fragment, r.HasFragment = strings.Cut(raw, "#")
	return r, true
}

// IsIPFSSourceURL reports whether raw is a device-local ipfs source.
func IsIPFSSourceURL(raw string) bool {
	_, ok := ParseIPFSSourceURL(raw)
	return ok
}
