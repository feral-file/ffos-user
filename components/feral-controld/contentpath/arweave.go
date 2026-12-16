package contentpath

import (
	"encoding/base32"
	"encoding/base64"
	"net/url"
	"strings"
)

// ar:// names an Arweave layer-1 transaction by its id. The id is the
// base64url SHA-256 of the transaction's signature, and the signature covers
// the transaction's data root, so the id commits to the bytes (see the
// arweave package for what the device checks and what it does not).
//
//	ar://<43-character base64url transaction id>[?<query>][#<fragment>]
//
// Not accepted, and why (each fails closed: the URI stays an unmapped `ar://`
// source the kiosk cannot load):
//
//   - `ar://<id>/<path>`: a path is meaningful only when the transaction is a
//     path manifest, and manifests are not resolved on the device. A path on
//     a plain transaction would otherwise be silently dropped and show the
//     wrong thing.
//   - `ar://<name>`: an ArNS name is a lookup in a second trusted system
//     (an AR.IO gateway), the same reason web3 refuses ENS names.
//   - an id that is not 43 characters of canonical base64url for 32 bytes.
//
// As for onchfs and web3 the kiosk loads http(s) only, so a work is given a
// device-local source whose host is a pure function of the transaction id:
//
//	https://<base32(id)>.arweave.invalid/[?<query>][#<fragment>]
//
// One origin per transaction, as for onchfs: the identity is one 32-byte id.
// ParseArweave and ParseArweaveSourceURL are each other's inverse for every
// URI ParseArweave accepts, and that is checked on the parse (roundTrips).

// ArweaveHostSuffix ends every device-local arweave source host.
const ArweaveHostSuffix = ".arweave.invalid"

const arweaveScheme = "ar://"

// arweaveTxIDLen is the length of a base64url-encoded 32-byte id.
const arweaveTxIDLen = 43

var arweaveBase32 = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// ArweaveTx is one parsed ar:// reference.
type ArweaveTx struct {
	// TxID is the 43-character base64url transaction id, case preserved
	// (base64url is case-sensitive).
	TxID string
	// Query and Fragment are raw, without "?" and "#"; Has* tell an empty
	// one from an absent one so the round trip is byte for byte.
	Query       string
	HasQuery    bool
	Fragment    string
	HasFragment bool
}

// ParseArweave parses an `ar://<txid>` URI. ok is false for anything the
// device cannot verify against a transaction id (see the file comment).
func ParseArweave(raw string) (ArweaveTx, bool) {
	if len(raw) < len(arweaveScheme) || !strings.EqualFold(raw[:len(arweaveScheme)], arweaveScheme) {
		return ArweaveTx{}, false
	}
	var a ArweaveTx
	rest := raw[len(arweaveScheme):]
	rest, a.Fragment, a.HasFragment = strings.Cut(rest, "#")
	rest, a.Query, a.HasQuery = strings.Cut(rest, "?")
	// One trailing slash is the same work; any further path is a manifest
	// path and is refused.
	rest = strings.TrimSuffix(rest, "/")
	if !isArweaveTxID(rest) {
		return ArweaveTx{}, false
	}
	a.TxID = rest
	if back, ok := ParseArweaveSourceURL(a.SourceURL()); !ok || back != a {
		return ArweaveTx{}, false
	}
	return a, true
}

// URI is the canonical ar:// spelling.
func (a ArweaveTx) URI() string {
	var b strings.Builder
	b.WriteString(arweaveScheme)
	b.WriteString(a.TxID)
	a.writeTail(&b)
	return b.String()
}

// SourceURL is the device-local https source for this work.
func (a ArweaveTx) SourceURL() string {
	var b strings.Builder
	b.WriteString("https://")
	b.WriteString(a.Host())
	b.WriteByte('/')
	a.writeTail(&b)
	return b.String()
}

// Origin is the scheme and host of SourceURL.
func (a ArweaveTx) Origin() string { return "https://" + a.Host() }

// Host is the work's reserved host: the transaction id in base32, which fits
// one DNS label (52 characters) and survives Chromium lower-casing it.
func (a ArweaveTx) Host() string {
	raw, _ := base64.RawURLEncoding.DecodeString(a.TxID)
	return arweaveBase32.EncodeToString(raw) + ArweaveHostSuffix
}

func (a ArweaveTx) writeTail(b *strings.Builder) {
	if a.HasQuery {
		b.WriteByte('?')
		b.WriteString(a.Query)
	}
	if a.HasFragment {
		b.WriteByte('#')
		b.WriteString(a.Fragment)
	}
}

// ParseArweaveSourceURL is ParseArweave's inverse. ok is false for any URL
// that is not exactly a SourceURL: a path other than "/", a port or userinfo,
// or a host that is not the canonical base32 of 32 bytes.
func ParseArweaveSourceURL(raw string) (ArweaveTx, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Opaque != "" {
		return ArweaveTx{}, false
	}
	a, ok := parseArweaveHost(u.Host)
	if !ok {
		return ArweaveTx{}, false
	}
	if p := u.EscapedPath(); p != "" && p != "/" {
		return ArweaveTx{}, false
	}
	a.Query, a.HasQuery = u.RawQuery, u.ForceQuery || u.RawQuery != ""
	_, a.Fragment, a.HasFragment = strings.Cut(raw, "#")
	return a, true
}

func parseArweaveHost(host string) (ArweaveTx, bool) {
	label, ok := strings.CutSuffix(strings.ToLower(host), ArweaveHostSuffix)
	if !ok || len(label) != 52 {
		return ArweaveTx{}, false
	}
	raw, err := arweaveBase32.DecodeString(label)
	if err != nil || len(raw) != 32 || arweaveBase32.EncodeToString(raw) != label {
		return ArweaveTx{}, false
	}
	return ArweaveTx{TxID: base64.RawURLEncoding.EncodeToString(raw)}, true
}

// IsArweaveSourceURL reports whether raw is a device-local arweave source.
func IsArweaveSourceURL(raw string) bool {
	_, ok := ParseArweaveSourceURL(raw)
	return ok
}

// isArweaveTxID accepts only the canonical spelling of 32 bytes: 43
// base64url characters whose last character carries no stray bits.
func isArweaveTxID(s string) bool {
	if len(s) != arweaveTxIDLen {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil && len(raw) == 32 && base64.RawURLEncoding.EncodeToString(raw) == s
}
