package arweave

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Real transactions, recorded from arweave.net on 2026-12-16 (testdata/). The
// verifier is checked against what a node actually sent, not against a
// transaction this package built: a signer and a verifier written by one
// author can agree on a mistake.
const (
	smallTx = "wbxjJ0Efy1maLoecZbJrZ20cGcunBHsZcBUXDDtIL0Y" // 778 bytes, one chunk
	midTx   = "x-AnoR9aCLOpvw7xYzaRZNuxDrwrkMU2kDFUbg3ZlxQ" // 458,687 bytes, two chunks
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixed fixture names
	require.NoError(t, err)
	return b
}

// fakeNode serves canned answers and records what it was asked. Tests never
// dial the network.
type fakeNode struct {
	name    string
	header  map[string][]byte
	offset  map[string][2]int64 // id -> end, size
	chunks  map[int64][2][]byte // weave offset -> data path, chunk
	err     error
	asked   []string
	mu      sync.Mutex
	tamper  func(offset int64, path, chunk []byte) ([]byte, []byte)
	hdrHook func(id string, h []byte) []byte
	items   map[string][]byte // id -> GraphQL answer
	data    map[string][]byte // id -> /raw bytes
}

func (n *fakeNode) Endpoint() string { return n.name }

func (n *fakeNode) note(s string) {
	n.mu.Lock()
	n.asked = append(n.asked, s)
	n.mu.Unlock()
}

func (n *fakeNode) Header(_ context.Context, id string) ([]byte, error) {
	n.note("tx/" + id)
	if n.err != nil {
		return nil, n.err
	}
	h, ok := n.header[id]
	if !ok {
		return nil, errMissing
	}
	if n.hdrHook != nil {
		return n.hdrHook(id, h), nil
	}
	return h, nil
}

func (n *fakeNode) Offset(_ context.Context, id string) (int64, int64, error) {
	n.note("offset/" + id)
	o, ok := n.offset[id]
	if !ok {
		return 0, 0, errMissing
	}
	return o[0], o[1], nil
}

func (n *fakeNode) Chunk(_ context.Context, off int64) ([]byte, []byte, error) {
	n.note("chunk/" + strconv.FormatInt(off, 10))
	c, ok := n.chunks[off]
	if !ok {
		return nil, nil, errMissing
	}
	if n.tamper != nil {
		p, ch := n.tamper(off, c[0], c[1])
		return p, ch, nil
	}
	return c[0], c[1], nil
}

func (n *fakeNode) Item(_ context.Context, id string) ([]byte, error) {
	n.note("graphql/" + id)
	if b, ok := n.items[id]; ok {
		return b, nil
	}
	return []byte(`{"data":{"transaction":null}}`), nil
}

func (n *fakeNode) Data(_ context.Context, id string, max int64) ([]byte, error) {
	n.note("raw/" + id)
	d, ok := n.data[id]
	if !ok {
		return nil, errMissing
	}
	if int64(len(d)) > max+1 {
		d = d[:max+1]
	}
	return d, nil
}

func decodeChunkFixture(t *testing.T, name string) (path, chunk []byte) {
	t.Helper()
	var raw struct {
		Chunk    string `json:"chunk"`
		DataPath string `json:"data_path"`
	}
	require.NoError(t, json.Unmarshal(fixture(t, name), &raw))
	path, err := base64.RawURLEncoding.DecodeString(raw.DataPath)
	require.NoError(t, err)
	chunk, err = base64.RawURLEncoding.DecodeString(raw.Chunk)
	require.NoError(t, err)
	return path, chunk
}

func offsetFixture(t *testing.T, id string) [2]int64 {
	t.Helper()
	var o struct{ Size, Offset string }
	require.NoError(t, json.Unmarshal(fixture(t, "tx_"+id+".offset.json"), &o))
	end, _ := strconv.ParseInt(o.Offset, 10, 64)
	size, _ := strconv.ParseInt(o.Size, 10, 64)
	return [2]int64{end, size}
}

func realNode(t *testing.T, name string) *fakeNode {
	t.Helper()
	n := &fakeNode{name: name, header: map[string][]byte{}, offset: map[string][2]int64{}, chunks: map[int64][2][]byte{}}
	for _, id := range []string{smallTx, midTx} {
		n.header[id] = fixture(t, "tx_"+id+".header.json")
		n.offset[id] = offsetFixture(t, id)
	}
	start := func(id string) int64 { o := n.offset[id]; return o[0] - o[1] + 1 }
	p, c := decodeChunkFixture(t, "tx_"+smallTx+".chunk0.json")
	n.chunks[start(smallTx)] = [2][]byte{p, c}
	p, c = decodeChunkFixture(t, "tx_"+midTx+".chunk0.json")
	n.chunks[start(midTx)] = [2][]byte{p, c}
	p, c = decodeChunkFixture(t, "tx_"+midTx+".chunk1.json")
	n.chunks[start(midTx)+262144] = [2][]byte{p, c}
	return n
}

func resolverOf(nodes ...Node) *Resolver { return NewResolverFromNodes(nodes, nil) }

func TestResolveRealSingleChunkTransaction(t *testing.T) {
	w, err := resolverOf(realNode(t, "a")).Resolve(context.Background(), Request{TxID: smallTx})
	require.NoError(t, err)
	assert.Len(t, w.Body, 778)
	assert.Equal(t, "text/html", w.ContentType, "from the signed Content-Type tag")
	assert.Equal(t, "a", w.ReadFrom)
}

func TestResolveRealTwoChunkTransaction(t *testing.T) {
	n := realNode(t, "a")
	w, err := resolverOf(n).Resolve(context.Background(), Request{TxID: midTx})
	require.NoError(t, err)
	assert.Len(t, w.Body, 458687)
	// Header, offset, then exactly the two chunks, in order.
	start := n.offset[midTx][0] - n.offset[midTx][1] + 1
	assert.Equal(t, []string{"tx/" + midTx, "offset/" + midTx,
		"chunk/" + strconv.FormatInt(start, 10), "chunk/" + strconv.FormatInt(start+262144, 10)}, n.asked)
}

// A real transaction whose PSS salt is not the hash length: pinning the salt
// to 32 refused it (found by the 2026-12-16 survey).
func TestVerifyHeaderAcceptsARealSignatureWithAnotherSaltLength(t *testing.T) {
	const id = "KCkhmQYXjfNYh3h7QVw8BF5g4U__nmI0HHwNYlx3Bq0"
	_, err := VerifyHeader(id, fixture(t, "tx_"+id+".header.json"))
	require.NoError(t, err)
}

func TestVerifyHeaderRefusesATamperedRealHeader(t *testing.T) {
	good := fixture(t, "tx_"+smallTx+".header.json")
	_, err := VerifyHeader(smallTx, good)
	require.NoError(t, err)

	mutate := func(f func(m map[string]any)) []byte {
		var m map[string]any
		require.NoError(t, json.Unmarshal(good, &m))
		f(m)
		b, _ := json.Marshal(m)
		return b
	}
	cases := map[string][]byte{
		"data_size changed": mutate(func(m map[string]any) { m["data_size"] = "779" }),
		"data_root changed": mutate(func(m map[string]any) {
			m["data_root"] = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
		}),
		"reward changed": mutate(func(m map[string]any) { m["reward"] = "1" }),
		"tag value changed": mutate(func(m map[string]any) {
			m["tags"].([]any)[0].(map[string]any)["value"] = base64.RawURLEncoding.EncodeToString([]byte("text/plain"))
		}),
		"another id's reply": mutate(func(m map[string]any) { m["id"] = midTx }),
	}
	for name, body := range cases {
		_, err := VerifyHeader(smallTx, body)
		assert.ErrorIs(t, err, ErrBadProof, name)
	}
	// A header of one transaction offered under another's id.
	_, err = VerifyHeader(midTx, good)
	assert.ErrorIs(t, err, ErrBadProof)
}

func TestResolveRefusesBytesThatDoNotProve(t *testing.T) {
	flip := func(off int64, path, chunk []byte) ([]byte, []byte) {
		c := bytes.Clone(chunk)
		c[len(c)/2] ^= 1
		return path, c
	}
	truncate := func(off int64, path, chunk []byte) ([]byte, []byte) { return path, chunk[:len(chunk)-1] }
	badPath := func(off int64, path, chunk []byte) ([]byte, []byte) {
		p := bytes.Clone(path)
		p[10] ^= 1
		return p, chunk
	}
	for name, tamper := range map[string]func(int64, []byte, []byte) ([]byte, []byte){"flipped bit": flip, "truncated chunk": truncate, "corrupt proof": badPath} {
		n := realNode(t, "liar")
		n.tamper = tamper
		_, err := resolverOf(n).Resolve(context.Background(), Request{TxID: midTx})
		assert.ErrorIs(t, err, ErrBadProof, name)
	}
}

func TestResolveRefusesAChunkFromAnotherPlace(t *testing.T) {
	// The mid transaction's second chunk, served where its first belongs: a
	// node that answers a different offset than it was asked.
	n := realNode(t, "liar")
	start := n.offset[midTx][0] - n.offset[midTx][1] + 1
	n.chunks[start] = n.chunks[start+262144]
	_, err := resolverOf(n).Resolve(context.Background(), Request{TxID: midTx})
	assert.ErrorIs(t, err, ErrBadProof)

	// Another transaction's chunk entirely.
	n = realNode(t, "liar")
	n.chunks[start] = n.chunks[n.offset[smallTx][0]-n.offset[smallTx][1]+1]
	_, err = resolverOf(n).Resolve(context.Background(), Request{TxID: midTx})
	assert.ErrorIs(t, err, ErrBadProof)
}

func TestResolveRefusesAnOffsetThatDisagreesWithTheSignedSize(t *testing.T) {
	n := realNode(t, "liar")
	o := n.offset[midTx]
	n.offset[midTx] = [2]int64{o[0], o[1] - 1}
	_, err := resolverOf(n).Resolve(context.Background(), Request{TxID: midTx})
	assert.ErrorIs(t, err, ErrBadProof)
}

func TestResolveFailsOverFromALyingNodeAndCoolsIt(t *testing.T) {
	liar := realNode(t, "liar")
	liar.tamper = func(off int64, path, chunk []byte) ([]byte, []byte) {
		c := bytes.Clone(chunk)
		c[0] ^= 1
		return path, c
	}
	honest := realNode(t, "honest")
	r := resolverOf(liar, honest)
	w, err := r.Resolve(context.Background(), Request{TxID: smallTx})
	require.NoError(t, err)
	assert.Equal(t, "honest", w.ReadFrom)

	// The liar now sits behind the honest node: the next read asks honest first.
	liar.asked = nil
	_, err = r.Resolve(context.Background(), Request{TxID: smallTx})
	require.NoError(t, err)
	assert.Empty(t, liar.asked)
}

func TestResolveAllNodesFailing(t *testing.T) {
	n1 := &fakeNode{name: "a", err: errors.New("connection refused")}
	n2 := &fakeNode{name: "b", err: errors.New("HTTP 503")}
	_, err := resolverOf(n1, n2).Resolve(context.Background(), Request{TxID: smallTx})
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrNotFound), "an outage is not a fact about the work")
}

func TestResolveNotFoundCoversBundledDataItems(t *testing.T) {
	// A data item inside an ANS-104 bundle has an id that is not a layer-1
	// transaction: nodes answer /tx/<id> with 404 (observed, docs/arweave.md).
	_, err := resolverOf(&fakeNode{name: "a"}, &fakeNode{name: "b"}).Resolve(context.Background(), Request{TxID: smallTx})
	assert.ErrorIs(t, err, ErrNotFound)
	assert.Contains(t, err.Error(), "data item")
}

func TestResolveNoNodes(t *testing.T) {
	_, err := resolverOf().Resolve(context.Background(), Request{TxID: smallTx})
	assert.ErrorIs(t, err, ErrUnsupported)
}

func TestContentTypeFromTags(t *testing.T) {
	tag := func(v string) []Tag { return []Tag{{Name: []byte("content-type"), Value: []byte(v)}} }
	assert.Equal(t, "image/png", ContentTypeFromTags(tag("image/png")))
	assert.Equal(t, "text/html; charset=utf-8", ContentTypeFromTags(tag("text/html; charset=utf-8")))
	assert.Equal(t, "text/html", ContentTypeFromTags(nil), "no tag: the web3 default")
	assert.Equal(t, "text/html", ContentTypeFromTags(tag("not a media type")))
	assert.Equal(t, "text/html", ContentTypeFromTags(tag("text/html\r\nX: y")), "a control byte is never carried into a header")
}

func TestDeepHashKnownShape(t *testing.T) {
	// Structure matters: [a][b] and [a b] must differ, which is what the
	// length-tagged blobs and lists exist for.
	a, b := []byte("a"), []byte("b")
	assert.NotEqual(t, DeepHash([]any{a, b}), DeepHash([]any{[]any{a, b}}))
	assert.NotEqual(t, DeepHash([]any{[]byte("ab")}), DeepHash([]any{a, b}))
	assert.Len(t, DeepHash([]any{a}), 48)
}

// ---- synthetic transactions: shapes the live network does not hand us on demand ----

var (
	keyOnce sync.Once
	key     *rsa.PrivateKey
)

func testKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	keyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 4096)
		require.NoError(t, err)
		key = k
	})
	return key
}

type synthetic struct {
	tags   [][2]string
	size   int64
	root   []byte
	format int
}

// sign builds a header the way an owner would. It shares DeepHash with the
// verifier, so it can only show the verifier accepts what it should; the
// recorded real transactions are what show the hash itself is right.
func (s synthetic) sign(t *testing.T) (id string, header []byte) {
	t.Helper()
	k := testKey(t)
	owner := k.N.FillBytes(make([]byte, 512))
	root := s.root
	if root == nil {
		root = bytes.Repeat([]byte{7}, 32)
	}
	var signedTags, jsonTags []any
	for _, tg := range s.tags {
		signedTags = append(signedTags, []any{[]byte(tg[0]), []byte(tg[1])})
		jsonTags = append(jsonTags, map[string]string{
			"name": base64.RawURLEncoding.EncodeToString([]byte(tg[0])), "value": base64.RawURLEncoding.EncodeToString([]byte(tg[1])),
		})
	}
	size := strconv.FormatInt(s.size, 10)
	msg := DeepHash([]any{[]byte("2"), owner, []byte{}, []byte("0"), []byte("1000"), []byte{}, signedTags, []byte(size), root})
	digest := sha256.Sum256(msg)
	sig, err := rsa.SignPSS(rand.Reader, k, crypto.SHA256, digest[:], &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
	require.NoError(t, err)
	sum := sha256.Sum256(sig)
	id = base64.RawURLEncoding.EncodeToString(sum[:])
	format := s.format
	if format == 0 {
		format = 2
	}
	header, err = json.Marshal(map[string]any{
		"format": format, "id": id, "last_tx": "", "owner": base64.RawURLEncoding.EncodeToString(owner), "tags": jsonTags,
		"target": "", "quantity": "0", "reward": "1000", "data_root": base64.RawURLEncoding.EncodeToString(root),
		"data_size": size, "signature": base64.RawURLEncoding.EncodeToString(sig),
	})
	require.NoError(t, err)
	return id, header
}

func syntheticNode(id string, header []byte) *fakeNode {
	return &fakeNode{name: "syn", header: map[string][]byte{id: header}, offset: map[string][2]int64{}, chunks: map[int64][2][]byte{}}
}

func TestSyntheticSignerIsAcceptedAndRefusalsAreByKind(t *testing.T) {
	cases := []struct {
		name string
		tx   synthetic
		want error
	}{
		{"too large by the signed size, before any chunk", synthetic{size: MaxWorkBytes + 1}, ErrTooLarge},
		{"path manifest", synthetic{size: 100, tags: [][2]string{{"Content-Type", "application/x.arweave-manifest+json"}}}, ErrUnsupported},
		{"bundle", synthetic{size: 100, tags: [][2]string{{"Bundle-Format", "binary"}, {"Bundle-Version", "2.0.0"}}}, ErrUnsupported},
		{"no data", synthetic{size: 0}, ErrNotFound},
	}
	for _, c := range cases {
		id, hdr := c.tx.sign(t)
		n := syntheticNode(id, hdr)
		_, err := resolverOf(n).Resolve(context.Background(), Request{TxID: id})
		assert.ErrorIs(t, err, c.want, c.name)
		for _, a := range n.asked {
			assert.NotContains(t, a, "chunk/", c.name+": no chunk is fetched for a work that is refused")
		}
	}
	// The same signer's ordinary transaction verifies.
	id, hdr := synthetic{size: 100}.sign(t)
	_, err := VerifyHeader(id, hdr)
	require.NoError(t, err)
}

func TestFormat1AndForeignKeysAreRefusedByKind(t *testing.T) {
	id, hdr := synthetic{size: 100, format: 1}.sign(t)
	_, err := VerifyHeader(id, hdr)
	assert.ErrorIs(t, err, ErrUnsupported)
}

func TestSignatureBySomeoneElsesKeyDoesNotVerify(t *testing.T) {
	// Swap the owner for another key's modulus: the id still hashes the
	// signature, but the signature no longer verifies under that owner.
	id, hdr := synthetic{size: 100}.sign(t)
	var m map[string]any
	require.NoError(t, json.Unmarshal(hdr, &m))
	other := bytes.Repeat([]byte{0xA5}, 512)
	other[0] |= 0x80
	m["owner"] = base64.RawURLEncoding.EncodeToString(other)
	b, _ := json.Marshal(m)
	_, err := VerifyHeader(id, b)
	assert.ErrorIs(t, err, ErrBadProof)
}

// ---- merkle paths ----

// buildTree is the data tree for chunks, in the layout ValidatePath reads,
// returning the root and each leaf's proof path.
func buildTree(chunks [][]byte) (root []byte, paths [][]byte) {
	type node struct {
		hash   []byte
		end    int64
		l, r   *node
		data   []byte // leaf only
		isLeaf bool
	}
	note := func(n int64) []byte {
		b := make([]byte, 32)
		binary.BigEndian.PutUint64(b[24:], uint64(n)) //nolint:gosec // n is a small non-negative test offset
		return b
	}
	var level []*node
	var off int64
	for _, c := range chunks {
		off += int64(len(c))
		d := hash256(c)
		level = append(level, &node{hash: hash256(hash256(d), hash256(note(off))), end: off, data: d, isLeaf: true})
	}
	for len(level) > 1 {
		var next []*node
		for i := 0; i < len(level); i += 2 {
			if i+1 == len(level) {
				next = append(next, level[i])
				continue
			}
			l, r := level[i], level[i+1]
			next = append(next, &node{hash: hash256(hash256(l.hash), hash256(r.hash), hash256(note(l.end))), end: r.end, l: l, r: r})
		}
		level = next
	}
	var walk func(n *node, prefix []byte, out *[][]byte)
	walk = func(n *node, prefix []byte, out *[][]byte) {
		if n.isLeaf {
			end := n.end
			*out = append(*out, append(append([]byte{}, prefix...), append(n.data, note(end)...)...))
			return
		}
		split := n.l.end
		p := append(append([]byte{}, prefix...), append(append(n.l.hash, n.r.hash...), note(split)...)...)
		walk(n.l, p, out)
		walk(n.r, p, out)
	}
	walk(level[0], nil, &paths)
	return level[0].hash, paths
}

func TestValidatePathOverBuiltTrees(t *testing.T) {
	for _, n := range []int{1, 2, 3, 5, 8} {
		var chunks [][]byte
		var total int64
		for i := 0; i < n; i++ {
			c := bytes.Repeat([]byte{byte(i + 1)}, 100+i*37)
			chunks = append(chunks, c)
			total += int64(len(c))
		}
		root, paths := buildTree(chunks)
		h := &Header{DataRoot: root, DataSize: total}
		var cur int64
		for i, c := range chunks {
			p, err := VerifyChunk(h, cur, paths[i], c)
			require.NoError(t, err, fmt.Sprintf("n=%d chunk %d", n, i))
			assert.Equal(t, cur, p.Left)
			cur = p.Right
		}
		assert.Equal(t, total, cur, "the chunks tile the data")

		// A proof for chunk 0 does not authorize chunk 1's bytes, nor starting
		// anywhere but where the reader needs next.
		if n > 1 {
			_, err := VerifyChunk(h, int64(len(chunks[0])), paths[0], chunks[0])
			assert.ErrorIs(t, err, ErrBadProof)
			_, err = VerifyChunk(h, 0, paths[0], chunks[1])
			assert.ErrorIs(t, err, ErrBadProof)
		}
	}
}

func TestValidatePathRefusesHostileInput(t *testing.T) {
	root, paths := buildTree([][]byte{bytes.Repeat([]byte{1}, 10), bytes.Repeat([]byte{2}, 10)})
	for name, path := range map[string][]byte{"empty": nil, "short": paths[0][:40], "odd length": append(bytes.Clone(paths[0]), 1)} {
		_, err := ValidatePath(root, 0, 20, path)
		assert.ErrorIs(t, err, ErrBadProof, name)
	}
	_, err := ValidatePath(root, 20, 20, paths[0])
	assert.ErrorIs(t, err, ErrBadProof, "offset outside the data")
	_, err = ValidatePath(root, 0, 0, paths[0])
	assert.ErrorIs(t, err, ErrBadProof, "no data")
}

// Verification cost on this machine, to be scaled by hand for an FF1-class
// CPU (see docs/arweave.md "Cost"): `go test -bench . ./arweave`.
func BenchmarkVerifyHeader(b *testing.B) {
	raw, _ := os.ReadFile(filepath.Join("testdata", "tx_"+smallTx+".header.json"))
	for i := 0; i < b.N; i++ {
		if _, err := VerifyHeader(smallTx, raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkVerifyChunk256KiB(b *testing.B) {
	raw, _ := os.ReadFile(filepath.Join("testdata", "tx_"+midTx+".chunk0.json"))
	hdr, _ := os.ReadFile(filepath.Join("testdata", "tx_"+midTx+".header.json"))
	h, err := VerifyHeader(midTx, hdr)
	if err != nil {
		b.Fatal(err)
	}
	var c struct {
		Chunk    string `json:"chunk"`
		DataPath string `json:"data_path"`
	}
	_ = json.Unmarshal(raw, &c)
	chunk, _ := base64.RawURLEncoding.DecodeString(c.Chunk)
	path, _ := base64.RawURLEncoding.DecodeString(c.DataPath)
	b.SetBytes(int64(len(chunk)))
	for i := 0; i < b.N; i++ {
		if _, err := VerifyChunk(h, 0, path, chunk); err != nil {
			b.Fatal(err)
		}
	}
}
