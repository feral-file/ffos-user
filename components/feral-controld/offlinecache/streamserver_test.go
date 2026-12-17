package offlinecache

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/ipfs"
)

type streamSources map[string]*ipfs.Stream

func (s streamSources) Stream(source string) (*ipfs.Stream, bool) {
	stream, ok := s[source]
	if ok {
		stream.Retain()
	}
	return stream, ok
}

const webmMagic = "\x1a\x45\xdf\xa3"

// webmStream is a finished stream of one raw-block WebM of size bytes.
func webmStream(t *testing.T, size int) (*ipfs.Stream, []byte) {
	t.Helper()
	data := make([]byte, size)
	copy(data, webmMagic)
	for i := 6; i < size; i++ {
		data[i] = byte(i % 251)
	}
	const leaf = 1 << 20
	var section []byte
	var links, sizes []byte
	for off := 0; off < size; off += leaf {
		part := data[off:min(off+leaf, size)]
		sum := sha256.Sum256(part)
		cid := append([]byte{1, 0x55, 0x12, 0x20}, sum[:]...)
		section = binary.AppendUvarint(section, uint64(len(cid)+len(part)))
		section = append(append(section, cid...), part...)
		// PBNode.Links{Hash}, UnixFS.blocksizes
		link := append([]byte{0x0a, byte(len(cid))}, cid...)          // #nosec G115 -- test lengths
		links = append(append(links, 0x12, byte(len(link))), link...) // #nosec G115 -- test lengths
		sizes = binary.AppendUvarint(append(sizes, 0x20), uint64(len(part)))
	}
	unixfs := binary.AppendUvarint([]byte{0x08, 0x02, 0x18}, uint64(size)) // #nosec G115 -- test lengths
	unixfs = append(unixfs, sizes...)
	node := binary.AppendUvarint(append(links, 0x0a), uint64(len(unixfs)))
	node = append(node, unixfs...)
	sum := sha256.Sum256(node)
	root := append([]byte{1, 0x70, 0x12, 0x20}, sum[:]...)
	body := append(binary.AppendUvarint(nil, 1), 'h')
	body = binary.AppendUvarint(body, uint64(len(root)+len(node)))
	body = append(append(append(body, root...), node...), section...)

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	t.Cleanup(gateway.Close)
	var stream *ipfs.Stream
	tree, err := ipfs.NewResolver([]string{gateway.URL}, t.TempDir(), 0, nil).Resolve(context.Background(), ipfs.Request{
		CID: root, CIDString: "bafytest",
		OnStream: func(s *ipfs.Stream) { s.Retain(); stream = s },
	})
	require.NoError(t, err)
	tree.Close()
	require.NotNil(t, stream)
	t.Cleanup(stream.Release)
	return stream, data
}

func (s streamSources) Fetch(context.Context, string) error { return nil }

// gatewayOnly maps the one link the test asks for, as the config switch would.
func gatewayOnly(raw string) string {
	if raw == "https://gateway.example/ipfs/x" {
		return "https://x.ipfs.invalid/"
	}
	return raw
}

func TestFetchSocket(t *testing.T) {
	root, err := os.MkdirTemp("", "ffs")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	require.NoError(t, ServeStreams(ctx, root, streamSources{}, gatewayOnly, zap.NewNop()))
	for request, want := range map[string]string{
		"https://gateway.example/ipfs/x": "ok https://x.ipfs.invalid/\n",
		"https://example.com/script.js":  "no\n",
	} {
		c, err := net.Dial("unix", filepath.Join(root, StreamSocketName))
		require.NoError(t, err)
		require.NoError(t, c.SetDeadline(time.Now().Add(10*time.Second)))
		_, err = io.WriteString(c, "ff-fetch 1 "+request+"\n")
		require.NoError(t, err)
		got, err := io.ReadAll(c)
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
		_ = c.Close()
	}
}

func TestStreamSocket(t *testing.T) {
	stream, data := webmStream(t, 9<<20)
	// A short directory: a unix socket path has a small limit.
	root, err := os.MkdirTemp("", "ffs")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, ServeStreams(ctx, root, streamSources{"ipfs-source": stream}, gatewayOnly, zap.NewNop()))
	info, err := os.Stat(filepath.Join(root, StreamSocketName))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	dial := func(hello string) (net.Conn, *bufio.Reader, string) {
		c, err := net.Dial("unix", filepath.Join(root, StreamSocketName))
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })
		require.NoError(t, c.SetDeadline(time.Now().Add(10*time.Second)))
		// The server may hang up on a bad hello before all of it is written.
		_, _ = io.WriteString(c, hello)
		r := bufio.NewReader(c)
		line, _ := r.ReadString('\n')
		return c, r, line
	}
	read := func(c net.Conn, r *bufio.Reader, off uint64, n uint32) ([]byte, error) {
		req := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint64(nil, off), n)
		if _, err := c.Write(req); err != nil {
			return nil, err
		}
		var size [4]byte
		if _, err := io.ReadFull(r, size[:]); err != nil {
			return nil, err
		}
		out := make([]byte, binary.BigEndian.Uint32(size[:]))
		_, err := io.ReadFull(r, out)
		return out, err
	}

	c, r, line := dial("ff-stream 1 ipfs-source\n")
	assert.Equal(t, "ok "+strconv.Itoa(len(data))+" video/webm\n", line)
	got, err := read(c, r, 0, 4)
	require.NoError(t, err)
	assert.Equal(t, webmMagic, string(got))
	got, err = read(c, r, uint64(len(data)-3), 100) // #nosec G115 -- test lengths
	require.NoError(t, err)
	assert.Equal(t, data[len(data)-3:], got)
	for _, past := range []uint64{uint64(len(data)), 1 << 63, ^uint64(0)} {
		got, err = read(c, r, past, 16)
		require.NoError(t, err)
		assert.Empty(t, got)
	}
	// A length outside the protocol ends the connection.
	_, err = read(c, r, 0, streamMaxRead+1)
	assert.Error(t, err)

	// Text after the hello, another hello included, is a malformed request.
	c, r, _ = dial("ff-stream 1 ipfs-source\n")
	_, err = io.WriteString(c, "ff-stream 1 ipfs-other\n")
	require.NoError(t, err)
	_, err = r.ReadByte()
	assert.Error(t, err)

	_, _, line = dial("ff-stream 1 ipfs-other\n")
	assert.Equal(t, "no\n", line)
	for _, hello := range []string{"GET / HTTP/1.1\n", "ff-stream 2 ipfs-source\n", strings.Repeat("a", streamMaxHello+1)} {
		_, _, line = dial(hello)
		assert.Empty(t, line)
	}
}
