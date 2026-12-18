package ipfs

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cidString(t *testing.T, b block) string {
	t.Helper()
	c, _, err := readCID(b.cid)
	require.NoError(t, err)
	return c.String()
}

// fakeKubo serves the two RPC calls the reader makes on a unix socket. blocks
// answers block/get by CID; exports answers dag/export by CID.
func fakeKubo(t *testing.T, blocks map[string][]byte, exports map[string][]byte, asked *[]string) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "k")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "a.sock")
	l, err := net.Listen("unix", sock)
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/block/get", func(w http.ResponseWriter, r *http.Request) {
		if asked != nil {
			*asked = append(*asked, "block:"+r.URL.Query().Get("arg"))
		}
		b, ok := blocks[r.URL.Query().Get("arg")]
		if !ok || r.Method != http.MethodPost {
			http.Error(w, "not found", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(b)
	})
	mux.HandleFunc("/api/v0/dag/export", func(w http.ResponseWriter, r *http.Request) {
		if asked != nil {
			*asked = append(*asked, "export:"+r.URL.Query().Get("arg"))
		}
		b, ok := exports[r.URL.Query().Get("arg")]
		if !ok {
			http.Error(w, "not found", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(b)
	})
	s := &http.Server{Handler: mux, ReadHeaderTimeout: time.Minute}
	go func() { _ = s.Serve(l) }()
	t.Cleanup(func() { _ = s.Close() })
	return sock
}

func TestKuboIsAskedFirst(t *testing.T) {
	art := newBlock(codecRaw, []byte("art"))
	var asked []string
	sock := fakeKubo(t, nil, map[string][]byte{cidString(t, art): car(art)}, &asked)
	// A gateway that would give a different answer proves it was not asked.
	other := gateway(t, 200, car(newBlock(codecRaw, []byte("other"))))
	r := NewResolver([]string{other}, t.TempDir(), 0, nil).WithKubo(sock)
	req := request(art, "")
	req.CIDString = cidString(t, art)
	tree, err := r.Resolve(context.Background(), req)
	require.NoError(t, err)
	defer tree.Close()
	assert.Equal(t, "art", read(t, tree.Files[""]))
	assert.Equal(t, []string{"export:" + req.CIDString}, asked)
}

func TestKuboPathIsWalkedHere(t *testing.T) {
	a := newBlock(codecRaw, []byte("a"))
	b := newBlock(codecRaw, []byte("b"))
	sub := pbNode(typeDirectory, nil, nil, 0, pbLink{"b.gif", b}, pbLink{"a.gif", a})
	root := pbNode(typeDirectory, nil, nil, 0, pbLink{"sub", sub}, pbLink{"x", newBlock(codecRaw, []byte("x"))})
	var asked []string
	sock := fakeKubo(t,
		map[string][]byte{cidString(t, root): root.data, cidString(t, sub): sub.data},
		map[string][]byte{cidString(t, b): car(b)}, &asked)
	r := NewResolver(nil, t.TempDir(), 0, nil).WithKubo(sock)
	r.endpoints = nil
	req := request(root, "sub/b.gif")
	req.CIDString = cidString(t, root)
	tree, err := r.Resolve(context.Background(), req)
	require.NoError(t, err)
	defer tree.Close()
	assert.Equal(t, "b", read(t, tree.Files["sub/b.gif"]))
	// Only the directories on the way and the file itself were asked for.
	assert.Equal(t, []string{"block:" + cidString(t, root), "block:" + cidString(t, sub), "export:" + cidString(t, b)}, asked)
}

func TestKuboLyingBlockIsRefusedAndAGatewayAnswers(t *testing.T) {
	b := newBlock(codecRaw, []byte("b"))
	sub := pbNode(typeDirectory, nil, nil, 0, pbLink{"b.gif", b})
	root := pbNode(typeDirectory, nil, nil, 0, pbLink{"sub", sub})
	// The node hands back some other directory for the root.
	forged := pbNode(typeDirectory, nil, nil, 0, pbLink{"sub", newBlock(codecRaw, []byte("evil"))})
	sock := fakeKubo(t, map[string][]byte{cidString(t, root): forged.data}, nil, nil)
	r := NewResolver([]string{gateway(t, 200, car(root, sub, b))}, t.TempDir(), 0, nil).WithKubo(sock)
	tree, err := r.Resolve(context.Background(), request(root, "sub/b.gif"))
	require.NoError(t, err)
	defer tree.Close()
	assert.Equal(t, "b", read(t, tree.Files["sub/b.gif"]))
}

func TestKuboDownFallsBackToGateways(t *testing.T) {
	art := newBlock(codecRaw, []byte("art"))
	r := NewResolver([]string{gateway(t, 200, car(art))}, t.TempDir(), 0, nil).WithKubo("/tmp/none-such.sock")
	assert.Equal(t, []string{kuboSource, r.endpoints[0]}, r.Sources())
	tree, err := r.Resolve(context.Background(), request(art, ""))
	require.NoError(t, err)
	defer tree.Close()
	assert.Equal(t, "art", read(t, tree.Files[""]))
}

func TestKuboCIDString(t *testing.T) {
	// The CIDv1 raw sha2-256 of "hello\n" as `ipfs add --raw-leaves --cid-version 1` names it.
	b := newBlock(codecRaw, []byte("hello\n"))
	assert.Equal(t, "bafkreicysg23kiwv34eg2d7qweipxwosdo2py4ldv42nbauguluen5v6am", cidString(t, b))
}
