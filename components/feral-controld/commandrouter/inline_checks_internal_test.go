package commandrouter

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/sigverify"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// TestCheckInlineDocument pins what the concurrent reads of an inline
// document hand back (feral-file#3597): each read's own result, whatever the
// others found, so the handler can keep reporting them in the old order.
func TestCheckInlineDocument(t *testing.T) {
	signed, err := os.ReadFile(filepath.Join("..", "sigverify", "testdata", "feed-dd875fbe.json"))
	if err != nil {
		t.Fatal(err)
	}
	unsigned := []byte(`{"dpVersion":"1.1.0","title":"t","items":[{"source":"https://example.com/a","duration":10,"license":"open"}]}`)
	// A wrong-typed rating fails the rating validation and the schema at
	// once: the handler must be able to report the rating one.
	badRating := []byte(`{"dpVersion":"1.1.0","title":"t","items":[{"source":"https://example.com/a","duration":10,"license":"open","contentRating":123}]}`)
	// Nothing wrong with its ratings, but a playlist needs a title.
	badSchema := []byte(`{"dpVersion":"1.1.0","items":[{"source":"https://example.com/a","duration":10,"license":"open"}]}`)

	tests := []struct {
		name        string
		doc         []byte
		verify      bool
		wantRating  bool
		wantSchema  bool
		wantDecode  bool
		wantStatus  sigverify.Status
		wantNoItems bool
	}{
		{name: "signed document, verified", doc: signed, verify: true, wantStatus: sigverify.StatusValid},
		{name: "signed document, signatures not judged", doc: signed},
		{name: "unsigned document", doc: unsigned, verify: true, wantStatus: sigverify.StatusUnsigned},
		{name: "wrong-typed rating fails two reads", doc: badRating, verify: true, wantRating: true, wantSchema: true, wantStatus: sigverify.StatusUnsigned},
		{name: "schema refusal alone", doc: badSchema, wantSchema: true},
		{name: "not JSON", doc: []byte(`{`), verify: true, wantRating: true, wantSchema: true, wantDecode: true, wantStatus: sigverify.StatusInvalid, wantNoItems: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			before := string(tc.doc)
			got := checkInlineDocument(zap.NewNop(), wrapper.NewJSON(), tc.doc, tc.verify)
			if string(tc.doc) != before {
				t.Fatal("a read changed the document bytes")
			}
			if (got.ratingErr != nil) != tc.wantRating {
				t.Errorf("ratingErr = %v, want error %v", got.ratingErr, tc.wantRating)
			}
			if (got.schemaErr != nil) != tc.wantSchema {
				t.Errorf("schemaErr = %v, want error %v", got.schemaErr, tc.wantSchema)
			}
			if tc.wantSchema && !errors.Is(got.schemaErr, dp1.ErrPlaylistInvalid) {
				t.Errorf("schemaErr = %v, want ErrPlaylistInvalid", got.schemaErr)
			}
			if (got.decodeErr != nil) != tc.wantDecode {
				t.Errorf("decodeErr = %v, want error %v", got.decodeErr, tc.wantDecode)
			}
			if tc.verify != (got.verdict != nil) {
				t.Fatalf("verdict present = %v, want %v", got.verdict != nil, tc.verify)
			}
			if tc.verify && got.verdict.Status != tc.wantStatus {
				t.Errorf("verdict status = %q, want %q", got.verdict.Status, tc.wantStatus)
			}
			if !tc.wantNoItems && (got.playlist == nil || len(got.playlist.Items) == 0) {
				t.Errorf("playlist not decoded: %+v", got.playlist)
			}
		})
	}
}
