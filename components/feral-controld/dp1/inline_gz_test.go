package dp1

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func gzipB64(t *testing.T, doc []byte) string {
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

// gzipB64Stored is gzipB64 without compression: the largest gzip a document
// of that size can have.
func gzipB64Stored(t *testing.T, doc []byte) string {
	t.Helper()
	var b bytes.Buffer
	zw, err := gzip.NewWriterLevel(&b, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(doc); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if b.Len() <= len(doc) {
		t.Fatal("stored gzip should be larger than its input")
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// paddedDoc is a JSON object of exactly n bytes.
func paddedDoc(n int) []byte {
	const head, tail = `{"p":"`, `"}`
	return []byte(head + strings.Repeat("a", n-len(head)-len(tail)) + tail)
}

// TestInflateInline pins the dp1_call_gz decode (feral-file#3597): the exact
// document comes back, and every malformed or oversize value is refused with
// ErrInlineGzip before more than the cap is inflated.
func TestInflateInline(t *testing.T) {
	doc := []byte(`{"dpVersion":"1.1.0","title":"a & <b>","items":[]}`)
	valid := gzipB64(t, doc)
	compressed, _ := base64.StdEncoding.DecodeString(valid)
	truncated := base64.StdEncoding.EncodeToString(compressed[:len(compressed)-6])
	corrupt := append([]byte(nil), compressed...)
	corrupt[len(corrupt)-5] ^= 0xff // CRC trailer
	// A JSON object of exactly the cap whose gzip (stored, no compression)
	// is larger than the cap.
	incompressible := paddedDoc(MaxInflatedInlineBytes)
	std := gzipB64(t, []byte(`{"a":"`+strings.Repeat("\xff\xfe", 64)+`"}`))
	urlSafe := strings.NewReplacer("+", "-", "/", "_").Replace(std)
	if urlSafe == std {
		t.Fatal("fixture must contain + or / to tell the alphabets apart")
	}

	for _, tc := range []struct {
		name    string
		encoded string
		want    []byte
	}{
		{"plain document, byte for byte", valid, doc},
		{"surrounding whitespace trimmed", gzipB64(t, []byte("\n "+string(doc)+"\n")), doc},
		{"exactly the cap", gzipB64(t, paddedDoc(MaxInflatedInlineBytes)), paddedDoc(MaxInflatedInlineBytes)},
		{"one byte over the cap (bomb)", gzipB64(t, paddedDoc(MaxInflatedInlineBytes+1)), nil},
		{"far over the cap (bomb)", gzipB64(t, paddedDoc(8*MaxInflatedInlineBytes)), nil},
		{"empty", "", nil},
		{"not base64", "%%%", nil},
		{"base64url alphabet refused", urlSafe, nil},
		{"unpadded refused", strings.TrimRight(gzipB64(t, []byte(`{"a":1}`)), "="), nil},
		{"not gzip", base64.StdEncoding.EncodeToString(doc), nil},
		{"truncated stream", truncated, nil},
		{"corrupt CRC", base64.StdEncoding.EncodeToString(corrupt), nil},
		{"JSON array", gzipB64(t, []byte(`[1,2]`)), nil},
		{"invalid JSON", gzipB64(t, []byte(`{"a":`)), nil},
		{"empty document", gzipB64(t, nil), nil},
		{"incompressible document at the cap", gzipB64Stored(t, incompressible), incompressible},
		{"compressed value larger than the cap", strings.Repeat("A", maxCompressedInlineBytes*4/3+8), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := InflateInline(tc.encoded)
			if tc.want == nil {
				if !errors.Is(err, ErrInlineGzip) {
					t.Fatalf("err = %v, want ErrInlineGzip", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("document changed: %d bytes, want %d", len(got), len(tc.want))
			}
		})
	}
}

// The cap is today's effective plaintext size of a sealed inline request:
// 4 MiB × 9/16. Senders mirror the number; a change here is a contract change.
func TestMaxInflatedInlineBytes(t *testing.T) {
	if MaxInflatedInlineBytes != 2359296 {
		t.Fatalf("MaxInflatedInlineBytes = %d, want 2359296 (2.25 MiB)", MaxInflatedInlineBytes)
	}
}
