package arweave

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/sha3"
)

type itemCase struct {
	sigType int
	tags    [][2]string
	data    []byte
	anchor  []byte
}

// signItem builds a signed item the way the types' signers do, returning the
// id and the GraphQL answer a gateway would give. It shares itemMessage with
// the verifier, so it shows what is refused and accepted per type; the real
// recorded item shows the message itself is right.
func (c itemCase) sign(t *testing.T) (string, []byte) {
	t.Helper()
	var tags []Tag
	var jsonTags []map[string]string
	for _, tg := range c.tags {
		tags = append(tags, Tag{[]byte(tg[0]), []byte(tg[1])})
		jsonTags = append(jsonTags, map[string]string{"name": tg[0], "value": tg[1]})
	}
	var owner, sig []byte
	msg := func(owner []byte) []byte {
		return itemMessage(c.sigType, owner, nil, c.anchor, encodeTags(tags), c.data)
	}
	switch c.sigType {
	case sigArweave:
		k := testKey(t)
		owner = k.N.FillBytes(make([]byte, 512))
		d := sha256.Sum256(msg(owner))
		s, err := rsa.SignPSS(rand.Reader, k, crypto.SHA256, d[:], nil)
		require.NoError(t, err)
		sig = s
	case sigEd25519, sigSolana:
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		require.NoError(t, err)
		owner = pub
		m := msg(owner)
		if c.sigType == sigSolana {
			m = []byte(hex.EncodeToString(m))
		}
		sig = ed25519.Sign(priv, m)
	case sigEthereum:
		k, err := secp256k1.GeneratePrivateKey()
		require.NoError(t, err)
		owner = k.PubKey().SerializeUncompressed()
		m := msg(owner)
		h := sha3.NewLegacyKeccak256()
		h.Write([]byte("\x19Ethereum Signed Message:\n" + strconv.Itoa(len(m))))
		h.Write(m)
		compact := ecdsa.SignCompact(k, h.Sum(nil), false) // v r s
		sig = append(append([]byte{}, compact[1:]...), compact[0])
	}
	sum := sha256.Sum256(sig)
	id := base64.RawURLEncoding.EncodeToString(sum[:])
	anchor := ""
	if len(c.anchor) > 0 {
		anchor = base64.RawURLEncoding.EncodeToString(c.anchor)
	}
	body, err := json.Marshal(map[string]any{"data": map[string]any{"transaction": map[string]any{
		"signature": base64.RawURLEncoding.EncodeToString(sig), "anchor": anchor, "recipient": "",
		"owner": map[string]string{"key": base64.RawURLEncoding.EncodeToString(owner)},
		"data":  map[string]string{"size": strconv.Itoa(len(c.data))}, "tags": jsonTags,
	}}})
	require.NoError(t, err)
	return id, body
}

func itemNode(id string, gql, data []byte) *fakeNode {
	return &fakeNode{name: "gw", items: map[string][]byte{id: gql}, data: map[string][]byte{id: data}}
}

// Real data items recorded from a gateway on 2026-12-16: the GraphQL answer and
// GET /raw/<id>. One Ed25519-sized key (a 22 KB PNG) and one RSA (2 bytes of
// HTML). Like the layer-1 fixtures, they show the signed message is the one
// real signers use, which a test-signed item cannot. The smallest real
// Ethereum item found was 2.3 MB, so that type has no fixture here; it was
// verified live (docs/arweave.md).
func TestResolveRealDataItems(t *testing.T) {
	cases := []struct {
		id, ct string
		size   int
	}{
		{"RqNbwdwH-i738FuKq8u_aWU_E_CJTRiyqQptPj7MqYg", "image/png", 22234},
		{"-xiErnFxHVgDl4b7k0h4N6zlZInPZJ0nxhuYXN3OEMM", "text/html", 2},
	}
	for _, c := range cases {
		gql := fixture(t, "item_"+c.id+".graphql.json")
		data := fixture(t, "item_"+c.id+".data")
		w, err := resolverOf(itemNode(c.id, gql, data)).Resolve(context.Background(), Request{TxID: c.id})
		require.NoError(t, err, c.id)
		assert.Len(t, w.Body, c.size)
		assert.Equal(t, c.ct, w.ContentType)

		tampered := append([]byte{}, data...)
		tampered[len(tampered)-1] ^= 1
		_, err = resolverOf(itemNode(c.id, gql, tampered)).Resolve(context.Background(), Request{TxID: c.id})
		assert.ErrorIs(t, err, ErrBadProof, c.id)
	}
}

func TestResolveItemBySignatureType(t *testing.T) {
	data := []byte("<svg xmlns='http://www.w3.org/2000/svg'/>")
	for _, st := range []int{sigArweave, sigEd25519, sigEthereum, sigSolana} {
		c := itemCase{sigType: st, data: data, tags: [][2]string{{"Content-Type", "image/svg+xml"}}, anchor: make([]byte, 32)}
		c.anchor[0] = 9
		id, gql := c.sign(t)
		w, err := resolverOf(itemNode(id, gql, data)).Resolve(context.Background(), Request{TxID: id})
		require.NoError(t, err, "signature type %d", st)
		assert.Equal(t, data, w.Body)
		assert.Equal(t, "image/svg+xml", w.ContentType)

		// The same item with one data byte changed, or one tag changed, is refused.
		bad := append([]byte{}, data...)
		bad[0] ^= 1
		_, err = resolverOf(itemNode(id, gql, bad)).Resolve(context.Background(), Request{TxID: id})
		assert.ErrorIs(t, err, ErrBadProof, "type %d: data", st)
		var m map[string]any
		require.NoError(t, json.Unmarshal(gql, &m))
		m["data"].(map[string]any)["transaction"].(map[string]any)["tags"].([]any)[0].(map[string]any)["value"] = "text/html"
		forged, _ := json.Marshal(m)
		_, err = resolverOf(itemNode(id, forged, data)).Resolve(context.Background(), Request{TxID: id})
		assert.ErrorIs(t, err, ErrBadProof, "type %d: tag", st)
	}
}

func TestResolveItemRefusals(t *testing.T) {
	data := []byte("x")
	id, gql := itemCase{sigType: sigEd25519, data: data, tags: [][2]string{{"Content-Type", "application/x.arweave-manifest+json"}}}.sign(t)
	_, err := resolverOf(itemNode(id, gql, data)).Resolve(context.Background(), Request{TxID: id})
	assert.ErrorIs(t, err, ErrUnsupported, "manifest")

	// A signature type that is not verified, here by the owner's length.
	other := []byte(`{"data":{"transaction":{"signature":"` + base64.RawURLEncoding.EncodeToString(make([]byte, 96)) +
		`","owner":{"key":"` + base64.RawURLEncoding.EncodeToString(make([]byte, 48)) + `"},"data":{"size":"1"},"tags":[]}}}`)
	sum := sha256.Sum256(make([]byte, 96))
	oid := base64.RawURLEncoding.EncodeToString(sum[:])
	_, err = resolverOf(itemNode(oid, other, data)).Resolve(context.Background(), Request{TxID: oid})
	assert.ErrorIs(t, err, ErrUnsupported)
}

func TestResolveItemTooLargeIsNotATrustedAnswer(t *testing.T) {
	data := []byte("x")
	id, gql := itemCase{sigType: sigEd25519, data: data}.sign(t)
	big := []byte(`{"data":{"transaction":{"data":{"size":"999999999"}}}}`)
	liar, honest := itemNode(id, big, data), itemNode(id, gql, data)
	liar.name, honest.name = "liar", "honest"
	w, err := resolverOf(liar, honest).Resolve(context.Background(), Request{TxID: id})
	require.NoError(t, err, "one node's unverified size does not end the read")
	assert.Equal(t, "honest", w.ReadFrom)

	_, err = resolverOf(liar).Resolve(context.Background(), Request{TxID: id})
	assert.ErrorIs(t, err, ErrTooLarge)

	// Bytes over the cap are refused whatever the node claimed.
	oversize := itemNode(id, gql, make([]byte, MaxWorkBytes+10))
	_, err = resolverOf(oversize).Resolve(context.Background(), Request{TxID: id})
	assert.ErrorIs(t, err, ErrTooLarge)
}

func TestEncodeTagsIsAvro(t *testing.T) {
	assert.Nil(t, encodeTags(nil))
	// count 1 (zig-zag 2), name "a", value "bc", terminator.
	assert.Equal(t, []byte{2, 2, 'a', 4, 'b', 'c', 0}, encodeTags([]Tag{{[]byte("a"), []byte("bc")}}))
}

// Verification cost of one item at the size cap: the deep hash over the data
// plus the signature.
func BenchmarkVerifyItem16MiB(b *testing.B) {
	data := make([]byte, MaxWorkBytes)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	msg := itemMessage(sigEd25519, pub, nil, nil, nil, data)
	sig := ed25519.Sign(priv, msg)
	sum := sha256.Sum256(sig)
	f := &itemFields{Signature: base64.RawURLEncoding.EncodeToString(sig)}
	f.Owner.Key = base64.RawURLEncoding.EncodeToString(pub)
	id := base64.RawURLEncoding.EncodeToString(sum[:])
	b.SetBytes(MaxWorkBytes)
	for i := 0; i < b.N; i++ {
		if _, err := VerifyItem(id, f, data); err != nil {
			b.Fatal(err)
		}
	}
}
