#pragma once
#include "ff/documents.hpp"
#include <optional>
#include <set>
struct sqlite3;
namespace ff {
// A single writer owns the database. A commit precedes any externally visible
// change of durable intent; a failed write leaves the live state untouched.
//
// Two saved layouts (feral-file/feral-file#3597, step 3):
//
// - Released layout: one row in `state`, compact JSON with every playlist
//   document inline. Used while every document is within what a released
//   player accepts, so a downgraded player reads exactly what it always did.
// - Reference layout: one row in `state_refs`, the same state with
//   `{"ref": "<digest>"}` in place of each document, and one row per document
//   in `documents`. Used once any document is larger. A state change then
//   writes the small state row only; a document is written once.
//
// While the reference layout is in use the `state` row is left as it was: a
// released player refuses to start on a document it cannot validate, so the
// row it reads must stay one it wrote or could have written. After a
// downgrade it resumes from that row. `state_refs` records the SHA-256 of the
// `state` row it was saved beside; if a released player has since rewritten
// that row, load() finds the mismatch and prefers the newer `state` row.
class Store {
 public:
  explicit Store(const std::string& path);
  ~Store();
  Store(const Store&) = delete;
  Store& operator=(const Store&) = delete;
  // The saved state. Its playlist slots hold documents (released layout) or
  // references (reference layout); read a referenced one with load_document().
  Json load();
  // The saved text of a referenced document, or empty when it is not stored.
  std::string load_document(const std::string& digest);
  void save(const Json& state);
  // Saves a state already serialized as compact JSON. Playback uses it so a
  // playlist document is serialized once, when admitted, not on every save.
  void save_text(const std::string& text);
  // Saves the reference layout: `text` is the state with references, and
  // `documents` every document it refers to. New ones are inserted, the rest
  // of the table is deleted, all in one transaction.
  void save_references(const std::string& text, const std::vector<DocumentPtr>& documents);
  // Moves a legacy `artworkPermissions` member out of the state into the
  // policy file. `state_changed` reports that the caller must save the state.
  Json load_global_policy(Json& playback_state, bool& state_changed);
  // Throws before publication; false means rename succeeded but directory sync failed.
  [[nodiscard]] bool save_global_policy(const Json& policy);

 private:
  std::string policy_path_;
  sqlite3* db_ = nullptr;
  int lock_ = -1;
  void exec(const char* sql);
  // Reference layout bookkeeping: whether its row exists, which documents the
  // table holds, and the digest of the `state` row (empty until first needed).
  bool references_ = false;
  std::set<std::string> stored_;
  std::optional<std::string> released_row_digest_;
  std::string released_row_digest();
};
Json initial_state();
void validate_global_policy(const Json& policy);
}
