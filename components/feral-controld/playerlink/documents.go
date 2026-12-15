package playerlink

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
)

// documentCache holds playlist documents fetched with playlist.get, by digest.
//
// Why it exists (feral-file/feral-file#3597): on protocol version 1 every
// snapshot carried each playlist in full, and controld re-read megabytes per
// second that nothing consumed. On version 2 a snapshot carries references,
// and a document crosses the socket once per digest.
//
// A digest names exact bytes, so an entry never goes stale; it is only ever
// unreferenced. Entries are immutable: callers receive the cached slice and
// must not modify it (json.RawMessage readers here only decode).
type documentCache struct {
	// fetching serializes fetches, so two callers that miss the same digest
	// make one playlist.get: the second finds the first's entry once it gets
	// the lock. It is taken only on a miss, and held across the fetch; mu is
	// not, so a cache hit never waits on the socket.
	fetching sync.Mutex
	mu       sync.Mutex
	entries  map[string]json.RawMessage
}

func (d *documentCache) get(digest string) (json.RawMessage, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	document, ok := d.entries[digest]
	return document, ok
}

// put stores a document and drops every entry outside keep, the digests the
// current snapshot names. That bounds the cache at what one snapshot can name
// (selected, presented, waiting): a document is held only while the player
// still reports it.
func (d *documentCache) put(digest string, document json.RawMessage, keep map[string]bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.entries == nil {
		d.entries = make(map[string]json.RawMessage)
	}
	for held := range d.entries {
		if !keep[held] {
			delete(d.entries, held)
		}
	}
	d.entries[digest] = document
}

func validDigest(digest string) bool {
	if len(digest) != sha256.Size*2 {
		return false
	}
	for _, c := range digest {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// resolveDocuments fills the document fields of a version 2 snapshot from the
// cache, fetching each missing digest once. A version 1 snapshot, which
// already carries its documents, is returned untouched.
//
// Readers of Snapshot.Playlist, PresentedPlaylist and WaitingSource.Playlist
// therefore need no knowledge of the protocol version.
func (c *Client) resolveDocuments(ctx context.Context, s *Snapshot) error {
	type slot struct {
		ref      *PlaylistRef
		document *json.RawMessage
	}
	slots := []slot{{s.PlaylistRef, &s.Playlist}, {s.PresentedPlaylistRef, &s.PresentedPlaylist}}
	if s.WaitingSource != nil {
		slots = append(slots, slot{s.WaitingSource.PlaylistRef, &s.WaitingSource.Playlist})
	}
	keep := make(map[string]bool, len(slots))
	for _, slot := range slots {
		if slot.ref != nil {
			keep[slot.ref.Digest] = true
		}
	}
	for _, slot := range slots {
		if slot.ref == nil {
			continue
		}
		if !validDigest(slot.ref.Digest) {
			return errors.New("native player returned an invalid playlist reference")
		}
		document, err := c.document(ctx, slot.ref.Digest, keep)
		if err != nil {
			return err
		}
		*slot.document = document
	}
	return nil
}

// document returns one document from the cache, fetching it on a miss. The
// second lookup, under the fetch lock, finds what a concurrent caller that
// missed the same digest has just stored.
func (c *Client) document(ctx context.Context, digest string, keep map[string]bool) (json.RawMessage, error) {
	if document, ok := c.documents.get(digest); ok {
		return document, nil
	}
	c.documents.fetching.Lock()
	defer c.documents.fetching.Unlock()
	if document, ok := c.documents.get(digest); ok {
		return document, nil
	}
	fetched, err := c.fetchDocument(ctx, digest)
	if err != nil {
		return nil, err
	}
	c.documents.put(digest, fetched, keep)
	return fetched, nil
}

// fetchDocument asks the player for a document and checks it against the
// digest that named it. The check is what lets the cache trust a digest as an
// identity: a reply for another document, or a changed one, is refused rather
// than stored under the wrong name.
func (c *Client) fetchDocument(ctx context.Context, digest string) (json.RawMessage, error) {
	var reply struct {
		Digest   string          `json:"digest"`
		Playlist json.RawMessage `json:"playlist"`
	}
	if err := c.Call(ctx, "playlist.get", map[string]any{"digest": digest}, &reply, nil); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(reply.Playlist)
	if reply.Digest != digest || hex.EncodeToString(sum[:]) != digest {
		return nil, errors.New("native player returned a playlist that does not match its digest")
	}
	return reply.Playlist, nil
}

// PlanOriginal reads only a playback.plan.v1 host's private projection.
// Older hosts preserved arbitrary publisher extensions under the same name.
func PlanOriginal(raw json.RawMessage) *commands.OriginalDocument {
	var plan struct {
		Version  int `json:"version"`
		Original struct {
			ID           *string `json:"id"`
			SHA256       string  `json:"sha256"`
			Verification string  `json:"verification"`
		} `json:"original"`
	}
	if json.Unmarshal(raw, &plan) != nil || plan.Version != 1 {
		return nil
	}
	original := plan.Original
	if original.ID == nil || len(*original.ID) > 4096 || strings.ContainsRune(*original.ID, 0) || !validDigest(original.SHA256) {
		return nil
	}
	switch original.Verification {
	case "valid", "invalid", "unsigned", "unchecked":
		return &commands.OriginalDocument{ID: *original.ID, SHA256: original.SHA256, Verification: original.Verification}
	default:
		return nil
	}
}
