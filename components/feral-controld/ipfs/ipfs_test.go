package ipfs

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

const root = "bafybeidswufvlpcqy4yzsr5wbbvbippr4afxc2dyoo6th2istbmuuqyeye"

type entry struct{ name, body string }

// node answers the three calls the reader makes, over one folder.
type node struct {
	files []entry
	calls []string
	// get, when set, replaces the folder's archive.
	get http.HandlerFunc
}

func (n *node) find(p string) (body string, dir, ok bool) {
	p = strings.Trim(strings.TrimPrefix(p, "/ipfs/"+root), "/")
	for _, f := range n.files {
		if f.name == p {
			return f.body, false, true
		}
		if p == "" || strings.HasPrefix(f.name, p+"/") {
			dir = true
		}
	}
	return "", dir, dir
}

func (n *node) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	arg := r.URL.Query().Get("arg")
	method := strings.TrimPrefix(r.URL.Path, "/api/v0/")
	n.calls = append(n.calls, method+" "+strings.TrimPrefix(arg, "/ipfs/"+root))
	body, dir, ok := n.find(arg)
	if !ok {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"Message": fmt.Sprintf("no link named %q under %s", arg, root)})
		return
	}
	switch method {
	case "files/stat":
		kind := "file"
		if dir {
			kind = "directory"
		}
		_, _ = fmt.Fprintf(w, `{"Type":%q,"Size":%d}`, kind, len(body))
	case "cat":
		_, _ = io.WriteString(w, body)
	case "get":
		if n.get != nil {
			n.get(w, r)
			return
		}
		if !dir {
			writeTar(w, entry{"file", body})
			return
		}
		files := make([]entry, 0, len(n.files))
		for _, f := range n.files {
			files = append(files, entry{root + "/" + f.name, f.body})
		}
		writeTar(w, files...)
	}
}

func writeTar(w io.Writer, files ...entry) {
	tw := tar.NewWriter(w)
	for _, f := range files {
		_ = tw.WriteHeader(&tar.Header{Name: f.name, Typeflag: tar.TypeReg, Size: int64(len(f.body)), Mode: 0o644})
		_, _ = io.WriteString(tw, f.body)
	}
	_ = tw.Close()
}

func testReader(t *testing.T, h http.Handler, l Limits) *Reader {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	r := newReader(func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", s.Listener.Addr().String())
	}, l)
	r.free = func(string) (int64, error) { return 1 << 50, nil }
	return r
}

func fetch(t *testing.T, r *Reader, p string) (*Tree, error) {
	t.Helper()
	ref, ok := contentpath.ParseIPFS("ipfs://" + root + p)
	require.True(t, ok)
	return r.Fetch(t.Context(), ref, t.TempDir())
}

var page = []entry{
	{"index.html", "<html><script src=sketch.js></script></html>"}, {"sketch.js", "draw()"},
	{"art/still", "\x89PNG\r\n\x1a\n0000"}, {"art/clip.mp4", "movie"}, {"deep/a/b.json", "{}"},
}

func TestFetchTakesWhatTheWorkNeeds(t *testing.T) {
	cases := map[string]struct {
		path  string
		files []string
	}{
		"a folder opens with everything in it":   {"/?seed=1", []string{"index.html", "sketch.js", "art/still", "art/clip.mp4", "deep/a/b.json"}},
		"a page named by path needs the folder":  {"/index.html", []string{"index.html", "sketch.js", "art/still", "art/clip.mp4", "deep/a/b.json"}},
		"a video comes alone":                    {"/art/clip.mp4", []string{"art/clip.mp4"}},
		"so does an image nothing has typed yet": {"/art/still", []string{"art/still"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			tree, err := fetch(t, testReader(t, &node{files: page}, DefaultLimits), tc.path)
			require.NoError(t, err)
			var got []string
			for p, f := range tree.Files {
				got = append(got, p)
				b, err := os.ReadFile(f.Disk)
				require.NoError(t, err)
				assert.Len(t, b, int(f.Size))
			}
			assert.ElementsMatch(t, tc.files, got)
		})
	}
}

func TestFetchTypesFilesAsAGatewayDoes(t *testing.T) {
	tree, err := fetch(t, testReader(t, &node{files: append([]entry{{"page", "<!DOCTYPE html><html></html>"}}, page...)}, DefaultLimits), "/")
	require.NoError(t, err)
	assert.Equal(t, "text/html", tree.Files["index.html"].ContentType)
	assert.Equal(t, "text/javascript; charset=utf-8", tree.Files["sketch.js"].ContentType)
	assert.Equal(t, "image/png", tree.Files["art/still"].ContentType, "typed from its bytes")
	assert.Equal(t, "text/html", tree.Files["page"].ContentType)
}

// An SVG is a document that can load the files beside it, but most stand alone
// in folders of thousands (PR #606 review F5).
func TestFetchReadsAnSVGsFolderOnlyWhenItNamesFiles(t *testing.T) {
	for body, folder := range map[string]bool{
		`<svg><image href="art.png"/></svg>`:                                                                true,
		`<svg><image xlink:href = './art.png'/></svg>`:                                                      true,
		`<?xml-stylesheet href="look.css"?><svg/>`:                                                          true,
		`<svg><style>@font-face{src:url( "f.woff2" )}</style></svg>`:                                        true,
		`<svg><style>@import "look.css";</style></svg>`:                                                     true,
		`<svg><style>@import url( look.css );</style></svg>`:                                                true,
		`<svg><style>@import "https://fonts.example/f.css";@import url(//cdn.example/g.css);</style></svg>`: false,
		`<svg><script>fetch("art.png")</script></svg>`:                                                      true,
		`<svg><image href="/art.png"/></svg>`:                                                               true,
		`<svg xmlns="http://www.w3.org/2000/svg"><use href="#a"/></svg>`:                                    false,
		`<svg><rect fill="url(#g)"/><image href="data:image/png;base64,AA"/></svg>`:                         false,
		`<svg><a href="https://example.org/"><image href="//cdn.example/x.png"/></a></svg>`:                 false,
	} {
		tree, err := fetch(t, testReader(t, &node{files: []entry{{"work.svg", body}, {"art.png", "png"}}}, DefaultLimits), "/work.svg")
		require.NoError(t, err)
		_, got := tree.Files["art.png"]
		assert.Equal(t, folder, got, body)
		assert.Equal(t, "image/svg+xml", tree.Files["work.svg"].ContentType)
	}
}

// A drawing in a folder past the limits still plays, without what it named.
func TestFetchTakesAnSVGAloneWhenItsFolderIsTooLarge(t *testing.T) {
	l := DefaultLimits
	l.MaxTreeBytes = 100
	r := testReader(t, &node{files: []entry{{"work.svg", `<svg><image href="art.png"/></svg>`}, {"art.png", "png"}, {"other", strings.Repeat("x", 200)}}}, l)
	tree, err := fetch(t, r, "/work.svg")
	require.NoError(t, err)
	assert.Len(t, tree.Files, 1)
	assert.Contains(t, tree.Files, "work.svg")
	tree.Release()
	assert.Zero(t, r.claimed)
}

func TestFetchNothingToOpen(t *testing.T) {
	n := &node{files: page}
	for _, p := range []string{"/art", "/missing.png"} {
		_, err := fetch(t, testReader(t, n, DefaultLimits), p)
		require.ErrorIs(t, err, ErrNotFound, p)
	}
	for _, c := range n.calls {
		assert.NotContains(t, c, "get", "a folder with nothing to open is not downloaded")
	}
}

func TestFetchHoldsTheLimits(t *testing.T) {
	for name, tc := range map[string]struct {
		path string
		set  func(*Limits)
	}{
		"a large file":       {"/art/clip.mp4", func(l *Limits) { l.MaxFileBytes = 4 }},
		"a large folder":     {"/", func(l *Limits) { l.MaxTreeBytes = 50 }},
		"many files":         {"/", func(l *Limits) { l.MaxPaths = 2 }},
		"a very deep folder": {"/", func(l *Limits) { l.MaxDepth = 2 }},
	} {
		t.Run(name, func(t *testing.T) {
			l := DefaultLimits
			tc.set(&l)
			_, err := fetch(t, testReader(t, &node{files: page}, l), tc.path)
			require.ErrorIs(t, err, ErrTooLarge)
		})
	}
	r := testReader(t, &node{files: page}, DefaultLimits)
	r.free = func(string) (int64, error) { return DefaultLimits.MinFreeBytes + 1, nil }
	_, err := fetch(t, r, "/")
	require.ErrorIs(t, err, ErrDiskFull)
}

// Fetches that run together share one disk: what one was promised is not free
// for the next, until it is written or given back (PR #606 review F1).
func TestFetchesTogetherKeepTheReserve(t *testing.T) {
	l := DefaultLimits
	l.MinFreeBytes = 1000
	body := strings.Repeat("x", 100)
	r := testReader(t, &node{files: []entry{{"clip.mp4", body}}}, l)
	r.free = func(string) (int64, error) { return 1000 + 2*100 + 50, nil } // room for one, staged and stored
	first, err := fetch(t, r, "/clip.mp4")
	require.NoError(t, err)
	assert.EqualValues(t, 100, r.claimed, "the store's copy is still to come")
	_, err = fetch(t, r, "/clip.mp4")
	var full *DiskFullError
	require.ErrorAs(t, err, &full)
	assert.EqualValues(t, 50, full.Need)
	assert.EqualValues(t, 100, r.claimed, "a refused fetch holds nothing")
	first.Release()
	first.Release()
	assert.Zero(t, r.claimed)
	_, err = fetch(t, r, "/clip.mp4")
	require.NoError(t, err)
}

// The node and the rest of the device write too, so a long write looks again.
func TestFetchStopsWhenTheDiskFillsMeanwhile(t *testing.T) {
	r := testReader(t, &node{files: []entry{{"clip.mp4", strings.Repeat("x", spaceCheckBytes+1)}}}, DefaultLimits)
	looks := 0
	r.free = func(string) (int64, error) {
		if looks++; looks == 1 {
			return 1 << 50, nil
		}
		return DefaultLimits.MinFreeBytes - 1, nil
	}
	_, err := fetch(t, r, "/clip.mp4")
	require.ErrorIs(t, err, ErrDiskFull)
	assert.Zero(t, r.claimed)
}

// The content is untrusted: its names never choose where a file lands.
func TestFetchRefusesNamesThatLeaveTheWork(t *testing.T) {
	for _, name := range []string{root + "/../../evil", root + "//x", root + "/a/../b", "loose"} {
		n := &node{files: page, get: func(w http.ResponseWriter, _ *http.Request) { writeTar(w, entry{name, "x"}) }}
		_, err := fetch(t, testReader(t, n, DefaultLimits), "/")
		require.ErrorContains(t, err, "refused a file named", name)
	}
}

func TestFetchStopsOnlyWhenNothingArrives(t *testing.T) {
	l := DefaultLimits
	l.Stall = 400 * time.Millisecond
	drip := func(n int, then func(r *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			tw := tar.NewWriter(w)
			_ = tw.WriteHeader(&tar.Header{Name: root + "/index.html", Typeflag: tar.TypeReg, Size: int64(n), Mode: 0o644})
			for range n {
				_, _ = io.WriteString(tw, "x")
				_ = tw.Flush()
				w.(http.Flusher).Flush()
				time.Sleep(100 * time.Millisecond)
			}
			then(r)
			_ = tw.Close()
		}
	}
	tree, err := fetch(t, testReader(t, &node{files: page, get: drip(12, func(*http.Request) {})}, l), "/")
	require.NoError(t, err, "slow is fine while bytes arrive")
	assert.EqualValues(t, 12, tree.Files["index.html"].Size)

	_, err = fetch(t, testReader(t, &node{files: page, get: drip(2, func(r *http.Request) { <-r.Context().Done() })}, l), "/")
	require.ErrorIs(t, err, ErrStalled)
}

// The node can fail after it has answered 200: a short archive, or a trailer.
func TestFetchNeverAcceptsHalfAWork(t *testing.T) {
	cut := func(w http.ResponseWriter, _ *http.Request) {
		_ = tar.NewWriter(w).WriteHeader(&tar.Header{Name: root + "/index.html", Typeflag: tar.TypeReg, Size: 100, Mode: 0o644})
		_, _ = io.WriteString(w, "only this")
	}
	trailer := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Trailer", "X-Stream-Error")
		writeTar(w, entry{root + "/index.html", "x"})
		w.Header().Set("X-Stream-Error", "block was not found")
	}
	for name, get := range map[string]http.HandlerFunc{"cut": cut, "trailer": trailer} {
		_, err := fetch(t, testReader(t, &node{files: page, get: get}, DefaultLimits), "/")
		require.Error(t, err, name)
		assert.False(t, errors.Is(err, ErrNotFound) || errors.Is(err, ErrTooLarge), "%s: worth another try", name)
	}
}
