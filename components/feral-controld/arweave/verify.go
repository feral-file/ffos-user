package arweave

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
)

// This file is the verifier, and nothing in it touches the network: it takes
// bytes a node sent and answers whether they are what the transaction id
// commits to. Every rule below is tagged with where the protocol states it;
// docs/arweave.md lists the sources and marks what was only observed.

// maxChunkBytes is the protocol's chunk size ceiling (256 KiB). A chunk
// larger than this cannot be a leaf of a valid data tree.
const maxChunkBytes = 256 * 1024

// hashSize and noteSize are the merkle node field widths: a node is
// hash(es) followed by a 32-byte big-endian offset note.
const (
	hashSize = 32
	noteSize = 32
)

// rsaOwnerBytes is the length of a 4096-bit RSA public modulus, the only
// owner key type this verifier accepts.
const rsaOwnerBytes = 512

// Tag is one decoded transaction tag. Tags are covered by the signature, so a
// verified header's tags are the owner's own words, whichever node sent them.
type Tag struct {
	Name  []byte
	Value []byte
}

// Header is a layer-1 format-2 transaction header after Verify.
type Header struct {
	ID       string
	Owner    []byte
	DataRoot []byte
	DataSize int64
	Tags     []Tag
}

// rawHeader is the JSON a node sends for GET /tx/<id>.
type rawHeader struct {
	Format    int    `json:"format"`
	ID        string `json:"id"`
	LastTx    string `json:"last_tx"`
	Owner     string `json:"owner"`
	Target    string `json:"target"`
	Quantity  string `json:"quantity"`
	Reward    string `json:"reward"`
	DataRoot  string `json:"data_root"`
	DataSize  string `json:"data_size"`
	Signature string `json:"signature"`
	Tags      []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"tags"`
}

func b64(s string) ([]byte, error) {
	// Arweave writes base64url without padding.
	return base64.RawURLEncoding.DecodeString(s)
}

// VerifyHeader decodes a node's answer to GET /tx/<wantID> and checks, in
// this order:
//
//  1. the id the node sent is the id asked for;
//  2. the id is base64url(SHA-256(signature))  — the definition of a
//     transaction id, so a header cannot be swapped under an id;
//  3. the signature is a valid RSA-PSS (SHA-256) signature by the header's
//     owner over the deep hash of the header's fields, which include the
//     tags, the data size and the data root.
//
// Passing means: whoever holds the owner's key signed exactly this data root
// and this size, and the id commits to that signature. It does not mean the
// transaction is in the chain (see docs/arweave.md "What verification
// proves").
func VerifyHeader(wantID string, body []byte) (*Header, error) {
	var h rawHeader
	if err := json.Unmarshal(body, &h); err != nil {
		return nil, fmt.Errorf("%w: header is not JSON: %w", ErrMalformedAnswer, err)
	}
	if h.ID != wantID {
		return nil, fmt.Errorf("%w: header is for transaction %q, not %q", ErrBadProof, h.ID, wantID)
	}
	if h.Format != 2 {
		// Format 1 carries its data inline and signs a different byte
		// string. Not implemented: such transactions predate 2019.
		return nil, fmt.Errorf("%w: transaction format %d (only format 2 is verified)", ErrUnsupported, h.Format)
	}
	sig, err := b64(h.Signature)
	if err != nil || len(sig) == 0 {
		return nil, fmt.Errorf("%w: signature does not decode", ErrMalformedAnswer)
	}
	sum := sha256.Sum256(sig)
	if base64.RawURLEncoding.EncodeToString(sum[:]) != wantID {
		return nil, fmt.Errorf("%w: id is not the SHA-256 of the signature", ErrBadProof)
	}
	owner, err := b64(h.Owner)
	if err != nil {
		return nil, fmt.Errorf("%w: owner does not decode", ErrMalformedAnswer)
	}
	if len(owner) != rsaOwnerBytes || len(sig) != rsaOwnerBytes {
		return nil, fmt.Errorf("%w: owner/signature of %d/%d bytes is not RSA-4096", ErrUnsupported, len(owner), len(sig))
	}
	target, err1 := b64(h.Target)
	lastTx, err2 := b64(h.LastTx)
	root, err3 := b64(h.DataRoot)
	if err1 != nil || err2 != nil || err3 != nil {
		return nil, fmt.Errorf("%w: target, last_tx or data_root does not decode", ErrMalformedAnswer)
	}
	size, err := strconv.ParseInt(h.DataSize, 10, 64)
	if err != nil || size < 0 || strconv.FormatInt(size, 10) != h.DataSize {
		return nil, fmt.Errorf("%w: data_size %q", ErrMalformedAnswer, h.DataSize)
	}
	tags := make([]Tag, 0, len(h.Tags))
	signedTags := make([]any, 0, len(h.Tags))
	for _, t := range h.Tags {
		n, errN := b64(t.Name)
		v, errV := b64(t.Value)
		if errN != nil || errV != nil {
			return nil, fmt.Errorf("%w: a tag does not decode", ErrMalformedAnswer)
		}
		tags = append(tags, Tag{Name: n, Value: v})
		signedTags = append(signedTags, []any{n, v})
	}
	// Signature data for format 2: the deep hash of this exact list.
	msg := DeepHash([]any{
		[]byte("2"), owner, target, []byte(h.Quantity), []byte(h.Reward), lastTx,
		signedTags, []byte(h.DataSize), root,
	})
	pub := &rsa.PublicKey{N: new(big.Int).SetBytes(owner), E: 65537}
	digest := sha256.Sum256(msg)
	// Arweave signs with RSA-PSS and SHA-256. The salt length is not fixed:
	// most measured transactions use 32, one real one (a test fixture) does
	// not verify with 32 and does when the length is taken from the
	// signature, so it is left to the verifier. A signature is still only
	// valid if it verifies under RSASSA-PSS for the owner's key.
	if err := rsa.VerifyPSS(pub, crypto.SHA256, digest[:], sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthAuto}); err != nil {
		return nil, fmt.Errorf("%w: signature does not verify: %w", ErrBadProof, err)
	}
	return &Header{ID: wantID, Owner: owner, DataRoot: root, DataSize: size, Tags: tags}, nil
}

// DeepHash is Arweave's structure-aware SHA-384 hash of a nested list of byte
// strings: a blob is H(H("blob"+len) || H(blob)), a list folds its elements
// into H("list"+n) one at a time.
func DeepHash(v any) []byte {
	switch t := v.(type) {
	case []byte:
		tag := sha384([]byte("blob" + strconv.Itoa(len(t))))
		return sha384(append(tag, sha384(t)...))
	case []any:
		acc := sha384([]byte("list" + strconv.Itoa(len(t))))
		for _, e := range t {
			acc = sha384(append(acc, DeepHash(e)...))
		}
		return acc
	}
	panic("arweave: DeepHash of an unsupported type")
}

func sha384(b []byte) []byte {
	s := sha512.Sum384(b)
	return s[:]
}

// Proof is what a verified data path says about one chunk.
type Proof struct {
	// Left and Right are the chunk's byte range within the transaction's
	// data, [Left, Right).
	Left, Right int64
	// LeafHash is SHA-256 of the chunk the leaf commits to.
	LeafHash []byte
}

// ValidatePath walks a chunk's data_path from root down to its leaf and
// returns the range the leaf covers, or ErrBadProof. dest is a byte offset
// inside the data the path must cover; size is the transaction's data size,
// which bounds the root.
//
// Node layout (ar_merkle): a branch is left(32) right(32) note(32), hashing
// to H(H(left) || H(right) || H(note)); a leaf is dataHash(32) note(32),
// hashing to H(H(dataHash) || H(note)). A note is a 32-byte big-endian byte
// offset: a branch's note is where the right subtree starts, a leaf's is
// where its chunk ends. Hashes here are SHA-256.
func ValidatePath(root []byte, dest, size int64, path []byte) (Proof, error) {
	if size <= 0 || dest < 0 || dest >= size {
		return Proof{}, fmt.Errorf("%w: offset %d outside data of %d bytes", ErrBadProof, dest, size)
	}
	id, left, right := root, int64(0), size
	for {
		switch {
		case len(path) == hashSize+noteSize:
			data, note := path[:hashSize], path[hashSize:]
			if !bytes.Equal(id, hash256(hash256(data), hash256(note))) {
				return Proof{}, fmt.Errorf("%w: leaf does not hash to its parent", ErrBadProof)
			}
			end, ok := noteInt(note)
			if !ok || end != right {
				// The leaf's own end must be the bound the branches left it.
				return Proof{}, fmt.Errorf("%w: leaf ends at %v, path bounds it at %d", ErrBadProof, end, right)
			}
			return Proof{Left: left, Right: right, LeafHash: append([]byte(nil), data...)}, nil
		case len(path) >= 2*hashSize+noteSize:
			l, r := path[:hashSize], path[hashSize:2*hashSize]
			note := path[2*hashSize : 2*hashSize+noteSize]
			if !bytes.Equal(id, hash256(hash256(l), hash256(r), hash256(note))) {
				return Proof{}, fmt.Errorf("%w: branch does not hash to its parent", ErrBadProof)
			}
			split, ok := noteInt(note)
			if !ok || split <= left || split >= right {
				return Proof{}, fmt.Errorf("%w: branch split %v outside (%d,%d)", ErrBadProof, split, left, right)
			}
			path = path[2*hashSize+noteSize:]
			if dest < split {
				id, right = l, split
			} else {
				id, left = r, split
			}
		default:
			return Proof{}, fmt.Errorf("%w: path of %d bytes is not a node", ErrBadProof, len(path))
		}
	}
}

func hash256(parts ...[]byte) []byte {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

// noteInt reads a 32-byte big-endian note as a non-negative int64.
func noteInt(note []byte) (int64, bool) {
	if len(note) != noteSize {
		return 0, false
	}
	for _, b := range note[:noteSize-8] {
		if b != 0 {
			return 0, false
		}
	}
	n := binary.BigEndian.Uint64(note[noteSize-8:])
	if n > 1<<62 {
		return 0, false
	}
	return int64(n), true
}

// VerifyChunk checks one chunk answer against the transaction's data root.
// want is the byte offset the reader needs next; the proof must start
// exactly there so chunks tile the data with no gap and no overlap.
func VerifyChunk(h *Header, want int64, dataPath, chunk []byte) (Proof, error) {
	if len(chunk) == 0 || len(chunk) > maxChunkBytes {
		return Proof{}, fmt.Errorf("%w: chunk of %d bytes", ErrBadProof, len(chunk))
	}
	p, err := ValidatePath(h.DataRoot, want, h.DataSize, dataPath)
	if err != nil {
		return Proof{}, err
	}
	if p.Left != want {
		return Proof{}, fmt.Errorf("%w: chunk starts at %d, wanted %d", ErrBadProof, p.Left, want)
	}
	if int64(len(chunk)) != p.Right-p.Left {
		return Proof{}, fmt.Errorf("%w: chunk is %d bytes, proof says %d", ErrBadProof, len(chunk), p.Right-p.Left)
	}
	if !bytes.Equal(hash256(chunk), p.LeafHash) {
		return Proof{}, fmt.Errorf("%w: chunk bytes do not match the proof's leaf", ErrBadProof)
	}
	return p, nil
}
