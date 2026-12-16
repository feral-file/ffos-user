package ipfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// block is one block of a test DAG.
type block struct {
	cid  []byte
	data []byte
}

func newBlock(codec byte, data []byte) block {
	sum := sha256.Sum256(data)
	return block{cid: append([]byte{1, codec, 0x12, 0x20}, sum[:]...), data: data}
}

type pbLink struct {
	name string
	to   block
}

// pbNode encodes a dag-pb block in the canonical order: links, then data.
func pbNode(kind int, data []byte, blocksizes []int, fanout int, links ...pbLink) block {
	var u []byte
	u = protowire.AppendTag(u, 1, protowire.VarintType)
	u = protowire.AppendVarint(u, uint64(kind)) // #nosec G115 -- test constant
	if data != nil {
		u = protowire.AppendTag(u, 2, protowire.BytesType)
		u = protowire.AppendBytes(u, data)
	}
	for _, s := range blocksizes {
		u = protowire.AppendTag(u, 4, protowire.VarintType)
		u = protowire.AppendVarint(u, uint64(s)) // #nosec G115 -- test length
	}
	if fanout > 0 {
		u = protowire.AppendTag(u, 6, protowire.VarintType)
		u = protowire.AppendVarint(u, uint64(fanout))
	}
	var n []byte
	for _, l := range links {
		var p []byte
		p = protowire.AppendTag(p, 1, protowire.BytesType)
		p = protowire.AppendBytes(p, l.to.cid)
		p = protowire.AppendTag(p, 2, protowire.BytesType)
		p = protowire.AppendString(p, l.name)
		n = protowire.AppendTag(n, 2, protowire.BytesType)
		n = protowire.AppendBytes(n, p)
	}
	n = protowire.AppendTag(n, 1, protowire.BytesType)
	n = protowire.AppendBytes(n, u)
	return newBlock(codecDagPB, n)
}

func chunkedFile(parts ...string) (block, []block) {
	var leaves []block
	var links []pbLink
	var sizes []int
	for _, p := range parts {
		leaf := newBlock(codecRaw, []byte(p))
		leaves = append(leaves, leaf)
		links = append(links, pbLink{to: leaf})
		sizes = append(sizes, len(p))
	}
	return pbNode(typeFile, nil, sizes, 0, links...), leaves
}

func car(blocks ...block) []byte {
	var out []byte
	section := func(b []byte) {
		out = binary.AppendUvarint(out, uint64(len(b)))
		out = append(out, b...)
	}
	section([]byte("header"))
	for _, b := range blocks {
		section(append(append([]byte{}, b.cid...), b.data...))
	}
	return out
}

func gateway(t *testing.T, status int, body []byte) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func request(root block, path string) Request {
	return Request{CID: root.cid, CIDString: "bafytest", Path: path}
}

func read(t *testing.T, f File) string {
	t.Helper()
	b, err := os.ReadFile(f.Path)
	require.NoError(t, err)
	sum := sha256.Sum256(b)
	assert.Equal(t, hex.EncodeToString(sum[:]), f.SHA256)
	assert.Equal(t, int64(len(b)), f.Size)
	return string(b)
}

func resolve(t *testing.T, root block, path string, blocks ...block) (map[string]string, error) {
	t.Helper()
	r := NewResolver([]string{gateway(t, 200, car(blocks...))}, t.TempDir(), 0, nil)
	tree, err := r.Resolve(context.Background(), request(root, path))
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	files := map[string]string{}
	for p, f := range tree.Files {
		files[p] = read(t, f)
	}
	return files, nil
}

func TestReadsARealGatewayAnswer(t *testing.T) {
	const id = "QmfLEdx86ZWbktM3ZQy8P19M5xJrnwwN9U95iZHs5X48zk"
	body, err := os.ReadFile("testdata/" + id + ".car")
	require.NoError(t, err)
	ref, ok := contentpath.ParseIPFS("ipfs://" + id)
	require.True(t, ok)
	req := Request{CID: ref.CID(), CIDString: ref.Label}

	tree, err := NewResolver([]string{gateway(t, 200, body)}, t.TempDir(), 0, nil).Resolve(context.Background(), req)
	require.NoError(t, err)
	require.Contains(t, tree.Files, "")
	assert.Equal(t, int64(428948), tree.Files[""].Size)
	assert.Equal(t, "image/gif", tree.Files[""].ContentType)

	// One flipped byte anywhere in a block and the work is not served.
	bad := bytes.Clone(body)
	bad[len(bad)-1] ^= 1
	_, err = NewResolver([]string{gateway(t, 200, bad)}, t.TempDir(), 0, nil).Resolve(context.Background(), req)
	assert.ErrorIs(t, err, ErrIncomplete)
}

func TestFilesAndDirectories(t *testing.T) {
	file, leaves := chunkedFile("hello ", "world")
	page := newBlock(codecRaw, []byte("<html></html>"))
	sub := pbNode(typeDirectory, nil, nil, 0, pbLink{"a.txt", file}, pbLink{"index.html", page})
	root := pbNode(typeDirectory, nil, nil, 0, pbLink{"sub", sub})
	all := append([]block{root, sub, file, page}, leaves...)

	files, err := resolve(t, file, "", all...)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"": "hello world"}, files)

	files, err = resolve(t, root, "sub/a.txt", all...)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"sub/a.txt": "hello world"}, files)

	// A page brings its whole directory, for its relative URLs.
	files, err = resolve(t, root, "sub/index.html", all...)
	require.NoError(t, err)
	assert.Len(t, files, 2)
	files, err = resolve(t, root, "sub/", all...)
	require.NoError(t, err)
	assert.Len(t, files, 2)

	_, err = resolve(t, root, "sub/none", all...)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = resolve(t, root, "sub/a.txt", root, sub, file)
	assert.ErrorIs(t, err, ErrIncomplete, "a block the gateway left out")
}

func TestShardedDirectory(t *testing.T) {
	a := newBlock(codecRaw, []byte("a"))
	b := newBlock(codecRaw, []byte("b"))
	deep := pbNode(typeShard, []byte{1}, nil, 256, pbLink{"07b.gif", b})
	other := pbNode(typeShard, []byte{1}, nil, 256, pbLink{"00c.gif", a})
	root := pbNode(typeShard, []byte{1}, nil, 256, pbLink{"01a.gif", a}, pbLink{"02", deep}, pbLink{"03", other})

	// A gateway sends only the shards on the way: "03" is absent.
	files, err := resolve(t, root, "b.gif", root, deep, b)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"b.gif": "b"}, files)

	// Not found is not provable without the right shard.
	_, err = resolve(t, root, "c.gif", root, deep, b)
	assert.ErrorIs(t, err, ErrIncomplete)

	// The whole directory needs every shard.
	_, err = resolve(t, root, "", root, deep, a, b)
	assert.ErrorIs(t, err, ErrIncomplete)
	files, err = resolve(t, root, "", root, deep, other, a, b)
	require.NoError(t, err)
	assert.Len(t, files, 3)
}

func TestRefusals(t *testing.T) {
	leaf := newBlock(codecRaw, []byte("x"))
	symlink := pbNode(typeSymlink, []byte("/etc/passwd"), nil, 0)
	_, err := resolve(t, symlink, "", symlink)
	assert.ErrorIs(t, err, ErrUnsupported)

	for _, name := range []string{"..", ".", "", "a/b"} {
		dir := pbNode(typeDirectory, nil, nil, 0, pbLink{name, leaf})
		_, err = resolve(t, dir, "", dir, leaf)
		assert.ErrorIs(t, err, ErrUnsupported, name)
	}

	// A parent that lies about its child's size.
	lying := pbNode(typeFile, nil, []int{5}, 0, pbLink{to: leaf})
	_, err = resolve(t, lying, "", lying, leaf)
	assert.ErrorIs(t, err, ErrUnsupported)

	cbor := newBlock(0x71, []byte{0xa0})
	_, err = resolve(t, cbor, "", cbor)
	assert.ErrorIs(t, err, ErrUnsupported)
}

func TestLimits(t *testing.T) {
	file, leaves := chunkedFile("12345", "67890")
	all := append([]block{file}, leaves...)
	r := NewResolver([]string{gateway(t, 200, car(all...))}, t.TempDir(), 0, nil)
	r.limits = Limits{Bytes: 9, Files: 1}
	_, err := r.Resolve(context.Background(), request(file, ""))
	assert.ErrorIs(t, err, ErrTooLarge)

	// One block named many times cannot expand past the limit.
	leaf := newBlock(codecRaw, []byte("12345"))
	bomb := pbNode(typeFile, nil, []int{5, 5, 5}, 0, pbLink{to: leaf}, pbLink{to: leaf}, pbLink{to: leaf})
	r = NewResolver([]string{gateway(t, 200, car(bomb, leaf))}, t.TempDir(), 0, nil)
	r.limits = Limits{Bytes: 12, Files: 1}
	_, err = r.Resolve(context.Background(), request(bomb, ""))
	assert.ErrorIs(t, err, ErrTooLarge)

	dir := pbNode(typeDirectory, nil, nil, 0, pbLink{"a", leaf}, pbLink{"b", leaf})
	r = NewResolver([]string{gateway(t, 200, car(dir, leaf))}, t.TempDir(), 0, nil)
	r.limits = Limits{Bytes: 100, Files: 1}
	_, err = r.Resolve(context.Background(), request(dir, ""))
	assert.ErrorIs(t, err, ErrTooLarge)

	bs, err := newBlocks(t.TempDir())
	require.NoError(t, err)
	defer bs.close()
	err = readCAR(bs, bytes.NewReader(car(all...)), 20)
	assert.ErrorIs(t, err, errClaimedTooLarge)
}

func TestGatewayFailover(t *testing.T) {
	leaf := newBlock(codecRaw, []byte("art"))
	good := gateway(t, 200, car(leaf))
	wrong := gateway(t, 200, car(newBlock(codecRaw, []byte("not the art"))))
	missing := gateway(t, 404, nil)
	broken := gateway(t, 429, nil)

	tree, err := NewResolver([]string{broken, missing, wrong, good}, t.TempDir(), 0, nil).Resolve(context.Background(), request(leaf, ""))
	require.NoError(t, err)
	assert.Equal(t, "art", read(t, tree.Files[""]))

	_, err = NewResolver([]string{missing, missing}, t.TempDir(), 0, nil).Resolve(context.Background(), request(leaf, ""))
	assert.ErrorIs(t, err, ErrNotFound)

	_, err = NewResolver([]string{broken, wrong}, t.TempDir(), 0, nil).Resolve(context.Background(), request(leaf, ""))
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "429"), err.Error())
}

func TestStalledGatewayIsGivenUpOn(t *testing.T) {
	leaf := newBlock(codecRaw, []byte("art"))
	release := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(s.Close)
	t.Cleanup(func() { close(release) })
	r := NewResolver([]string{s.URL, gateway(t, 200, car(leaf))}, t.TempDir(), 100*time.Millisecond, nil)
	tree, err := r.Resolve(context.Background(), request(leaf, ""))
	require.NoError(t, err)
	assert.Equal(t, "art", read(t, tree.Files[""]))
}
