package arweave

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"
)

// ANS-104 bundled data items. An item has its own signature and its id is the
// SHA-256 of that signature, and the signature covers the item's data whole,
// so "these bytes are what this id names" is provable from the item alone:
// the bundle and the layer-1 transaction that carries it are not needed.
//
// No measured gateway serves the item's binary encoding. GET /raw/<id> is the
// data only, so the other fields come from the gateway's GraphQL answer and
// every one of them is checked by the signature: a wrong field, or a value the
// JSON could not carry exactly (a tag that is not UTF-8), fails verification
// and the item is refused.

// Signature types, the numbers of the ANS-104 reference implementation
// (arbundles). Types 1, 2 and 4 are verified, 3 as an Ethereum personal
// message; the rest are refused.
const (
	sigArweave  = 1 // RSA-4096 PSS
	sigEd25519  = 2
	sigEthereum = 3 // secp256k1, EIP-191
	sigSolana   = 4 // ed25519
)

// itemFields is what a node's GraphQL answer says about one item. Untrusted.
type itemFields struct {
	Signature string `json:"signature"`
	Anchor    string `json:"anchor"`
	Recipient string `json:"recipient"`
	Owner     struct {
		Key string `json:"key"`
	} `json:"owner"`
	Data struct {
		Size string `json:"size"`
	} `json:"data"`
	Tags []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"tags"`
}

// parseItemFields reads the GraphQL answer to itemQuery. A null transaction is
// errMissing.
func parseItemFields(body []byte) (*itemFields, error) {
	var r struct {
		Data *struct {
			Transaction *itemFields `json:"transaction"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("%w: GraphQL answer: %w", ErrMalformedAnswer, err)
	}
	if r.Data == nil {
		return nil, fmt.Errorf("%w: GraphQL answered no data", ErrMalformedAnswer)
	}
	if r.Data.Transaction == nil {
		return nil, errMissing
	}
	return r.Data.Transaction, nil
}

// encodeTags writes tags in the Avro form ANS-104 §1.3.1 gives and the
// reference implementation emits: one block with a positive count, then a
// zero; no tags is no bytes. The signature covers these bytes, so an item
// whose signer chose another legal encoding (several blocks) does not verify.
func encodeTags(tags []Tag) []byte {
	if len(tags) == 0 {
		return nil
	}
	long := func(b []byte, n int) []byte { return binary.AppendVarint(b, int64(n)) } // zig-zag
	b := long(nil, len(tags))
	for _, t := range tags {
		b = append(long(b, len(t.Name)), t.Name...)
		b = append(long(b, len(t.Value)), t.Value...)
	}
	return long(b, 0)
}

// itemMessage is what an item's owner signs: the deep hash of the fields, in
// the order of the reference implementation. Note that ANS-104's text omits
// the signature type and lists tags as pairs; neither reproduces a real
// signature (docs/arweave.md "Contracts read").
func itemMessage(sigType int, owner, target, anchor, tags, data []byte) []byte {
	return DeepHash([]any{
		[]byte("dataitem"), []byte("1"), []byte(strconv.Itoa(sigType)),
		owner, target, anchor, tags, data,
	})
}

// sigTypesFor lists the signature types an owner key of this length may be.
// GraphQL does not carry the type; trying each is safe because a type is only
// accepted if its own signature verifies over a message that names it.
func sigTypesFor(owner, sig []byte) []int {
	switch {
	case len(owner) == rsaOwnerBytes && len(sig) == rsaOwnerBytes:
		return []int{sigArweave}
	case len(owner) == ed25519.PublicKeySize && len(sig) == ed25519.SignatureSize:
		return []int{sigSolana, sigEd25519}
	case len(owner) == 65 && len(sig) == 65:
		return []int{sigEthereum}
	}
	return nil
}

// spellings are the byte strings a GraphQL anchor or recipient may stand for.
func spellings(s string) [][]byte {
	if s == "" {
		return [][]byte{nil}
	}
	var out [][]byte
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil && len(b) == 32 {
		out = append(out, b)
	}
	if len(s) == 32 {
		out = append(out, []byte(s))
	}
	return out
}

func checkSignature(sigType int, owner, msg, sig []byte) bool {
	switch sigType {
	case sigArweave:
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(owner), E: 65537}
		digest := sha256.Sum256(msg)
		// Salt length is left to the verifier: unlike layer-1
		// transactions, bundlers' salts were not measured to be uniform.
		return rsa.VerifyPSS(pub, crypto.SHA256, digest[:], sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthAuto}) == nil
	case sigEd25519:
		return ed25519.Verify(owner, msg, sig)
	case sigSolana:
		// Solana signers sign the message's hex text where a wallet will
		// not sign raw bytes (measured on a real type-4 item); accept
		// either, both are the owner's signature over this deep hash.
		return ed25519.Verify(owner, []byte(hex.EncodeToString(msg)), sig) || ed25519.Verify(owner, msg, sig)
	case sigEthereum:
		return checkEthereum(owner, msg, sig)
	}
	return false
}

// checkEthereum verifies an EIP-191 personal_sign over msg: the signature is
// r(32) s(32) v(1) and the owner is the 65-byte uncompressed public key.
func checkEthereum(owner, msg, sig []byte) bool {
	if len(sig) != 65 {
		return false
	}
	h := sha3.NewLegacyKeccak256()
	h.Write([]byte("\x19Ethereum Signed Message:\n" + strconv.Itoa(len(msg))))
	h.Write(msg)
	v := sig[64]
	if v >= 27 {
		v -= 27
	}
	if v > 1 {
		return false
	}
	compact := append([]byte{27 + v}, sig[:64]...)
	pub, _, err := ecdsa.RecoverCompact(compact, h.Sum(nil))
	if err != nil {
		return false
	}
	want, err := secp256k1.ParsePubKey(owner)
	return err == nil && pub.IsEqual(want)
}

// VerifyItem checks that data is the data of the item wantID describes: the id
// is SHA-256 of the signature, and the signature verifies over the fields and
// the whole data. It returns the item's tags.
func VerifyItem(wantID string, f *itemFields, data []byte) ([]Tag, error) {
	sig, err := b64(f.Signature)
	if err != nil || len(sig) == 0 {
		return nil, fmt.Errorf("%w: item signature does not decode", ErrMalformedAnswer)
	}
	sum := sha256.Sum256(sig)
	if base64.RawURLEncoding.EncodeToString(sum[:]) != wantID {
		return nil, fmt.Errorf("%w: id is not the SHA-256 of the item's signature", ErrBadProof)
	}
	owner, err := b64(f.Owner.Key)
	if err != nil {
		return nil, fmt.Errorf("%w: item owner does not decode", ErrMalformedAnswer)
	}
	types := sigTypesFor(owner, sig)
	if len(types) == 0 {
		return nil, fmt.Errorf("%w: item signature type with a %d-byte owner and %d-byte signature", ErrUnsupported, len(owner), len(sig))
	}
	tags := make([]Tag, 0, len(f.Tags))
	for _, t := range f.Tags {
		tags = append(tags, Tag{Name: []byte(t.Name), Value: []byte(t.Value)})
	}
	raw := encodeTags(tags)
	for _, anchor := range spellings(f.Anchor) {
		for _, target := range spellings(f.Recipient) {
			for _, st := range types {
				if checkSignature(st, owner, itemMessage(st, owner, target, anchor, raw, data), sig) {
					return tags, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("%w: item signature does not verify over these fields and data", ErrBadProof)
}
