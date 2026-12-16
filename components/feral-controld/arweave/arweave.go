// Package arweave reads a work that is one Arweave layer-1 transaction or one
// ANS-104 bundled data item, addressed by `ar://<id>`, and verifies its bytes
// against that id.
//
// # What the device checks, and what that proves
//
// An Arweave transaction id is base64url(SHA-256(signature)). The signature
// is the owner's RSA-PSS signature over a deep hash of the transaction's
// fields, among them the tags, the data size and the data_root, the root of a
// SHA-256 merkle tree over the data's chunks. So an id commits, through two
// hashes and one signature, to the bytes. The reader therefore does not trust
// the node that serves them:
//
//  1. GET /tx/<id>: the header. The id must be the SHA-256 of the header's
//     signature, and the signature must verify over the header's fields
//     (VerifyHeader). A node cannot substitute another header under this id.
//  2. GET /tx/<id>/offset: where the data sits in the weave. This is only a
//     locator; a wrong answer makes step 3 fail, not succeed.
//  3. GET /chunk/<offset> for each chunk: its data_path must prove the chunk
//     under the header's data_root, at exactly the offset the reader needs
//     next (VerifyChunk). Chunks must tile [0, data_size).
//
// A bundled data item (item.go) is an id that is not a layer-1 transaction.
// Its id is the hash of its own signature, which covers its data whole, so it
// is verified from the item alone: the bundle and the chain are not needed.
//
// A gateway serving wrong bytes, or right bytes with a forged or truncated
// proof, fails step 1 or 3 with ErrBadProof and the next node is tried; it
// is never served. Whole-file `GET /<id>` is not used at all: it carries no
// proof.
//
// What this does NOT prove: that the transaction was mined into the chain.
// That would need the block header and proof-of-work, which a device that
// trusts no node would have to follow from a known block; the device does
// not. A valid-looking transaction its owner signed but never broadcast would
// verify. Authenticity ("these are the bytes this id names") is checked;
// permanence ("the network stores them") is the node's word. For a player
// that shows bytes by id, the first is the property that matters.
//
// # What it refuses
//
//   - ar://<id>/<path>: a path is meaningful only on a path manifest, which
//     is a JSON index served by gateway logic, not data (contentpath refuses
//     the URI; a transaction tagged as a manifest is refused here too).
//   - Transactions tagged Bundle-Format: their bytes are a bundle, not a
//     work, and the items inside have ids that are not on layer 1.
//   - data items of a signature type other than Arweave, ed25519, Solana and
//     Ethereum.
//   - transaction format 1, and a layer-1 owner key that is not RSA-4096.
//   - works over MaxWorkBytes; the signed data_size is checked before any
//     chunk is fetched.
package arweave

import (
	"errors"
	"fmt"
	"mime"
	"strings"
)

// Errors a read ends with. ErrNotFound, ErrTooLarge and ErrUnsupported are
// answers about the work; the rest are failures of a node and another node
// may do better.
var (
	// ErrNotFound means the nodes asked have neither a layer-1 transaction nor
	// an indexed data item with this id.
	ErrNotFound = errors.New("arweave: nothing with that id")
	// ErrTooLarge means the signed data_size exceeds MaxWorkBytes.
	ErrTooLarge = errors.New("arweave: work is too large")
	// ErrUnsupported means the transaction is of a kind this reader does not
	// serve (manifest, bundle, format 1, non-RSA key). It is a property of the
	// transaction, so no other node can do better.
	ErrUnsupported = errors.New("arweave: unsupported transaction")
	// ErrBadProof means a node's answer failed verification: a header that
	// does not match the id, a signature that does not verify, a chunk that
	// does not prove under the data root. The node is lying or broken.
	ErrBadProof = errors.New("arweave: verification failed")
	// ErrMalformedAnswer means a node's answer does not decode at all.
	ErrMalformedAnswer = errors.New("arweave: a node's answer does not decode")
)

// MaxWorkBytes bounds one work held in memory. 16 MiB is 64 chunks. Larger
// works stay on the gateway path as before and are out of scope.
const MaxWorkBytes = 16 << 20

// Request is one ar:// reference, as contentpath.ArweaveTx parsed it.
type Request struct {
	// TxID is the 43-character base64url transaction id.
	TxID string
}

// Work is one verified transaction.
type Work struct {
	TxID string
	// Body is the transaction's data, every chunk of it verified.
	Body []byte
	// ContentType is what the device serves Body as; see ContentTypeFromTags.
	ContentType string
	// ReadFrom is the endpoint the verified bytes came from.
	ReadFrom string
}

// defaultContentType is what a verified transaction with no usable
// Content-Type tag is served as, the same default web3 works have.
const defaultContentType = "text/html"

// ContentTypeFromTags reads the type from the transaction's Content-Type tag.
//
// Tags are covered by the owner's signature, so unlike a gateway's header
// this is the owner's own declaration and the one source of a type that is
// itself verified. A node cannot change it. It is still the owner's word:
// the same as an origin's Content-Type header, and no more trusted than that.
// The first Content-Type tag wins (the protocol does not say what a second
// one means). A value that does not parse as a media type, or carries a
// control byte, is ignored, as is an absent tag.
func ContentTypeFromTags(tags []Tag) string {
	for _, t := range tags {
		if !strings.EqualFold(string(t.Name), "Content-Type") {
			continue
		}
		v := string(t.Value)
		if len(v) > 128 || strings.ContainsAny(v, "\r\n\x00") {
			break
		}
		if mt, _, err := mime.ParseMediaType(v); err == nil && strings.Contains(mt, "/") {
			return v
		}
		break
	}
	return defaultContentType
}

// refusedByTags reports a transaction whose bytes are not a work: a bundle,
// or a path manifest.
func refusedByTags(tags []Tag) error {
	for _, t := range tags {
		name := strings.ToLower(string(t.Name))
		val := strings.ToLower(string(t.Value))
		switch {
		case name == "bundle-format":
			return fmt.Errorf("%w: tagged Bundle-Format (the data is a bundle, not a work)", ErrUnsupported)
		case name == "content-type" && strings.HasPrefix(val, "application/x.arweave-manifest"):
			return fmt.Errorf("%w: a path manifest (ar://<manifest>/<path> is not resolved on the device)", ErrUnsupported)
		}
	}
	return nil
}
