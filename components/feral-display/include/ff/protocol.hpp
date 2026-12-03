#pragma once
#include "ff/playback.hpp"
#include <deque>
#include <functional>
#include <unordered_map>

namespace ff {
struct Connection {
  std::string token = uuid();
  bool negotiated = false;
  bool subscribed = false;
  std::string client;
  // Negotiated by hello. Version 2 differs from 1 in one way: every snapshot
  // this connection receives carries playlist references, and playlist.get
  // returns a document by digest. The envelope `v` stays 1 in both.
  int version = 1;
  uint64_t last_event = 0;
};
// A request frame prepared off the host loop (feral-file/feral-file#3597,
// step 3). Parsing a large frame and validating, serializing and hashing its
// playlist took 0.7 s on an FF1 at 16 MiB, all of it on the loop that also
// draws frames. admit_frame() does that work; the loop then only runs the
// command, which names the playlist by reference.
//
// Every frame goes through admit_frame(), on the worker or inline, so a
// request is the same request whatever its size: one fingerprint for its
// receipt, one order of checks.
struct Admission {
  // The parsed request. A playlist that admit_frame() took out is replaced by
  // its reference in params.
  Json request;
  // The document that reference names, or null. `validated` is set when it
  // passed validation here. One that failed is still handed over, unmarked:
  // the command then validates it itself and answers exactly as it always
  // did, after its own checks of the other params.
  DocumentPtr document;
  // Set when the frame itself is not a request: the reply to send as is.
  std::optional<Json> reply;
};
// Pure: reads only its argument. Safe on any thread. (It reads the C locale
// through std::stod in display validation, like the rest of the host; nothing
// in this process may call setlocale once threads run.)
Admission admit_frame(std::string_view body);

class Protocol {
 public:
  explicit Protocol(Playback& playback, bool artwork_permissions = true, bool offline_capsules = false)
      : playback_(playback), artwork_permissions_(artwork_permissions), offline_capsules_(offline_capsules) {}
  // `admission` is the frame's Admission when its request came from
  // admit_frame(); its document is held before the command runs.
  Json receive(Connection& connection, const Json& request, const Admission* admission = nullptr);
  void set_cache_clear(std::function<void()> clear) { clear_cache_ = std::move(clear); }
  // See Playback::set_document_disposer; the socket server owns the thread.
  void set_document_disposer(std::function<void(std::vector<DocumentPtr>)> fn) { playback_.set_document_disposer(std::move(fn)); }
  std::optional<Json> event(Connection& connection);
  void disconnected(const Connection& connection);
 private:
  Playback& playback_;
  const bool artwork_permissions_;
  const bool offline_capsules_;
  std::function<void()> clear_cache_;
  struct Receipt { std::string fingerprint; Json response; };
  std::unordered_map<std::string, Receipt> receipts_;
  std::deque<std::string> receipt_order_;
  size_t receipt_bytes_ = 0;
  std::string input_connection_;
  // The snapshot this connection receives: references on version 2; on
  // version 1, documents inline while they fit the frame its released peer
  // reads, references once they would not.
  Json snapshot_for(const Connection& connection) const;
};
std::string frame(const Json& value);
}
