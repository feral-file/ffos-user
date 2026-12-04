package commandrouter

import (
	"sync"

	"github.com/display-protocol/dp1-go/extension/contentrating"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/sigverify"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// inlineChecks holds what the four reads of one inline playlist document
// found. Each read is independent of the others: it takes the same bytes and
// changes nothing.
type inlineChecks struct {
	ratingErr error
	schemaErr error
	decodeErr error
	playlist  *dp1.Playlist
	// verdict is nil when signatures were not judged.
	verdict *sigverify.Verdict
}

// checkInlineDocument runs the content-rating validation, the DP-1 schema
// check, the typed decode and the signature verification of doc at the same
// time and waits for all four (feral-file/feral-file#3597).
//
// Why at once: each one reads the whole document on one core, and on a 9 MB
// playlist they took 2.6 s one after another on an FF1 against 1.3 s together.
// The time is the controller's wait for its reply.
//
// What must remain true:
//   - Every read sees doc itself, the bytes the signer covered. None may write
//     to it.
//   - The caller reports the results in the order the reads used to run
//     (rating, schema, decode, signature), so a document with several faults
//     is refused for the same one as before.
//
// Trade-off accepted: a document refused by an early check now also pays for
// the later ones. All four are bounded by the inline size cap, and the command
// already runs under the heavy gate, so this cannot be multiplied by a storm.
func checkInlineDocument(logger *zap.Logger, decoder wrapper.JSON, doc []byte, verify bool) inlineChecks {
	var (
		out inlineChecks
		wg  sync.WaitGroup
	)
	// Each goroutine writes its own fields of out and nothing else; wg.Wait
	// publishes them to the caller.
	run := func(f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f()
		}()
	}
	run(func() { out.ratingErr = contentrating.ValidatePlaylistFragment(doc) })
	run(func() { out.schemaErr = dp1.CheckInlineCast(logger, "dp1_call", doc) })
	run(func() { out.decodeErr = decoder.Unmarshal(doc, &out.playlist) })
	if verify {
		run(func() {
			verdict := sigverify.Verify(doc)
			out.verdict = &verdict
		})
	}
	wg.Wait()
	return out
}
