#pragma once
#include "ff/json.hpp"
#include <memory>
#include <unordered_map>
#include <vector>

namespace ff {
// A playlist document, held once and never changed (feral-file/feral-file#3597,
// step 3). `text` is its compact JSON, serialized when it was admitted, and
// `digest` the SHA-256 of that text: the identity protocol version 2 reports
// and the key it is stored under.
//
// Why it exists: the document used to live inside the playback state, so every
// state change (next, pause, select) copied, compared, serialized and rewrote
// it. Measured on an FF1 at 16 MiB that was 0.31 s per change, 67% of it the
// save. The state now holds a reference, and a change touches no document.
struct Document {
  Json json;
  std::string text;
  std::string digest;
  // Set once the document passed the live-cast validation (not the more
  // lenient check of a restored state), before it is shared. Playback then
  // does not validate it again: admission off the host loop validates there.
  bool validated = false;
};
using DocumentPtr = std::shared_ptr<const Document>;

// Serializes and hashes the document once. build_document returns it still
// writable, for a caller that validates before sharing it.
std::shared_ptr<Document> build_document(Json json);
DocumentPtr make_document(Json json);

// The documents the playback state refers to, by digest.
//
// A state slot that holds a playlist (`playlist`, and `playlist` inside
// `cohortPlan`, `pendingUpdate`, `boot` and `schedule`) holds a reference,
// `{"ref": "<digest>"}`, in memory. resolve() accepts a reference or a
// document, so code that reads a slot does not care which it was handed: a
// command's params and a state loaded from disk still carry documents.
class Documents {
 public:
  static bool is_reference(const Json& slot);
  // Stores the document (or finds the one already held with the same bytes)
  // and returns its reference.
  Json intern(Json document);
  Json intern(const DocumentPtr& document);
  // Stores the document and returns the one held under its digest, which is
  // an earlier copy when the same bytes were already held. Share that one:
  // sharing the argument would keep two copies of equal documents alive.
  DocumentPtr hold(const DocumentPtr& document);
  // Null when the digest is not held.
  DocumentPtr find(const std::string& digest) const;
  // The document a reference names; null for anything else, a document
  // included.
  DocumentPtr of(const Json& slot) const;
  // The document behind a reference, or `slot` itself when it is not one.
  // Throws storage_corrupt for a reference to a document that is not held:
  // the state and this table are written and swept together, so that is a
  // defect, never an input error.
  const Json& resolve(const Json& slot) const;
  // Drops every document whose digest is not in `live`. A dropped document
  // is kept aside, still alive, until take_unshared() hands it out: freeing a
  // 16 MiB document takes tens of milliseconds, which the host loop must not
  // spend.
  void retain(const std::vector<std::string>& live);
  // The dropped documents nothing else holds any more (an occurrence may keep
  // one for a while). The caller owns them and frees them where it can afford
  // to.
  std::vector<DocumentPtr> take_unshared();

 private:
  std::unordered_map<std::string, DocumentPtr> held_;
  std::vector<DocumentPtr> dropped_;
};
}
