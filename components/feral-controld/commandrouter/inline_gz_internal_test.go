package commandrouter

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/control"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
)

func gzipB64ForTest(t *testing.T, doc []byte) string {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write(doc); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func wireCommand(t *testing.T, cmd commands.Type, request string) commands.Command {
	t.Helper()
	var c commands.Command
	if err := json.Unmarshal([]byte(`{"command":"`+string(cmd)+`","request":`+request+`}`), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// TestResolveInlineGz pins the one place dp1_call_gz becomes dp1_call
// (feral-file#3597): the decoded map and the wire token both carry the exact
// document, the compressed member is gone, every other member survives byte
// for byte, and malformed or misplaced values are refused.
func TestResolveInlineGz(t *testing.T) {
	sealed := control.WithPrincipal(context.Background(), control.Principal{ControllerID: "c", Role: control.RoleController})
	// `&`, `<` and `>` are what a re-marshal would HTML-escape.
	doc := []byte(`{"dpVersion":"1.1.0","title":"a & <b>","items":[{"id":"i","source":"https://x/?a=1&b=2"}]}`)
	gz := gzipB64ForTest(t, doc)

	t.Run("sealed request is rewritten to the plain form", func(t *testing.T) {
		in := wireCommand(t, commands.CMD_DISPLAY_PLAYLIST,
			`{"intent":{"action":"now_display"},"dp1_call_gz":"`+gz+`","note":"<&>"}`)
		got, err := resolveInlineGz(sealed, in)
		if err != nil {
			t.Fatal(err)
		}
		if _, present := got.Arguments[dp1CallGzArg]; present {
			t.Fatal("dp1_call_gz left in Arguments (it would reach the player)")
		}
		if _, ok := got.Arguments["dp1_call"].(map[string]any); !ok {
			t.Fatalf("dp1_call = %T, want a decoded object", got.Arguments["dp1_call"])
		}
		if _, present := in.Arguments["dp1_call"]; present {
			t.Fatal("the caller's Arguments map was mutated")
		}
		raw, ok := got.RawArgument("dp1_call")
		if !ok || !bytes.Equal(raw, doc) {
			t.Fatalf("wire dp1_call = %s, want the exact document", raw)
		}
		if _, ok := got.RawArgument(dp1CallGzArg); ok {
			t.Fatal("dp1_call_gz left in RawArguments")
		}
		if note, _ := got.RawArgument("note"); string(note) != `"<&>"` {
			t.Fatalf("other member changed: %s", note)
		}
		if intent, _ := got.RawArgument("intent"); string(intent) != `{"action":"now_display"}` {
			t.Fatalf("intent changed: %s", intent)
		}
	})

	t.Run("commands without dp1_call_gz are untouched", func(t *testing.T) {
		in := wireCommand(t, commands.CMD_DISPLAY_PLAYLIST, `{"dp1_call":{"items":[]}}`)
		got, err := resolveInlineGz(sealed, in)
		if err != nil || !bytes.Equal(got.RawArguments, in.RawArguments) {
			t.Fatalf("err = %v, raw = %s", err, got.RawArguments)
		}
	})

	t.Run("other commands are not resolved", func(t *testing.T) {
		in := wireCommand(t, commands.CMD_SET_VOLUME, `{"dp1_call_gz":"`+gz+`"}`)
		got, err := resolveInlineGz(sealed, in)
		if err != nil || got.Arguments["dp1_call"] != nil {
			t.Fatalf("err = %v, args = %v", err, got.Arguments)
		}
	})

	for _, cmd := range []commands.Type{commands.CMD_DOWNLOAD_PLAYLIST, commands.CMD_DOWNLOAD_PLAYLIST_ITEM} {
		t.Run(string(cmd)+" is resolved", func(t *testing.T) {
			got, err := resolveInlineGz(sealed, wireCommand(t, cmd, `{"dp1_call_gz":"`+gz+`","source":"s"}`))
			if err != nil {
				t.Fatal(err)
			}
			if raw, _ := got.RawArgument("dp1_call"); !bytes.Equal(raw, doc) {
				t.Fatalf("wire dp1_call = %s", raw)
			}
		})
	}

	for _, tc := range []struct {
		name    string
		ctx     context.Context
		request string
	}{
		{"plaintext request", context.Background(), `{"dp1_call_gz":"` + gz + `"}`},
		{"both forms", sealed, `{"dp1_call":{},"dp1_call_gz":"` + gz + `"}`},
		{"not a string", sealed, `{"dp1_call_gz":{}}`},
		{"null", sealed, `{"dp1_call_gz":null}`},
		{"corrupt", sealed, `{"dp1_call_gz":"H4sIAAAA"}`},
		{"not an object", sealed, `{"dp1_call_gz":"` + gzipB64ForTest(t, []byte(`[]`)) + `"}`},
	} {
		t.Run("refused: "+tc.name, func(t *testing.T) {
			_, err := resolveInlineGz(tc.ctx, wireCommand(t, commands.CMD_DISPLAY_PLAYLIST, tc.request))
			if !errors.Is(err, dp1.ErrInlineGzip) {
				t.Fatalf("err = %v, want ErrInlineGzip", err)
			}
		})
	}
}

// A refusal answers in the shape of the command that carried it: the
// offline-cache commands with an invalid_request body, displayPlaylist with
// an error.
func TestInlineGzFailureShape(t *testing.T) {
	err := errInlineGzPlaintext
	body, gotErr := inlineGzFailure(commands.CMD_DOWNLOAD_PLAYLIST, err)
	m, ok := body.(map[string]any)
	if gotErr != nil || !ok || m["ok"] != false {
		t.Fatalf("download: body = %v, err = %v", body, gotErr)
	}
	if e, _ := m["error"].(map[string]any); e["code"] != "invalid_request" {
		t.Fatalf("download: error = %v", m["error"])
	}
	if body, gotErr = inlineGzFailure(commands.CMD_DISPLAY_PLAYLIST, err); body != nil || !errors.Is(gotErr, dp1.ErrInlineGzip) {
		t.Fatalf("display: body = %v, err = %v", body, gotErr)
	}
}
