#include "ff/protocol.hpp"
#include "ff/sha256.hpp"
#include <algorithm>

namespace ff {
namespace {
// The identity of a mutating request for its receipt: the SHA-256 of the
// request serialized without `id` and `deadlineMs`, which a retry may change.
// It replaces the serialized text itself, which made every receipt hold a
// copy of the playlist it carried; at the receipt bound of 8 frames that was
// up to 32 MiB at today's frame size (feral-file/feral-file#3597, step 3).
// Equal requests still give equal fingerprints, and a different operation
// under a reused key still differs.
//
// The text is built member by member, in the object's own (sorted) order, so
// it is byte-identical to dumping a copy with those two members erased,
// without one more copy of the request tree. It still holds the serialized
// request at once; feeding the digest incrementally would avoid that, if a
// larger frame ever makes it matter.
std::string request_fingerprint(const Json& request) {
  std::string text = "{";
  for (auto it = request.begin(); it != request.end(); ++it) {
    if (it.key() == "id" || it.key() == "deadlineMs") continue;
    if (text.size() > 1) text += ',';
    text += Json(it.key()).dump();
    text += ':';
    text += it.value().dump();
  }
  text += '}';
  return sha256_hex(text);
}
}
std::string frame(const Json& value) {
  auto body = value.dump();
  require(!body.empty() && body.size() <= max_frame, "frame_size", "Reply exceeds frame limit");
  uint32_t n = static_cast<uint32_t>(body.size());
  std::string output(4, '\0');
  for (int i = 0; i < 4; ++i) output[i] = static_cast<char>(n >> ((3 - i) * 8));
  return output + body;
}
// A version 1 reader takes every playlist inline, in frames its released peer
// caps at 4 MiB (feral-controld and feral-watchdog before
// feral-file/feral-file#3597 step 3). A snapshot that would exceed that frame
// is sent in the reference form instead: the alternative is a reply that
// reader refuses as an invalid frame length, every time. That is what the
// released watchdog did on an FF1 playing a 14 MB playlist: its health check
// failed and it restarted the player once a minute. A reader that ignores the
// playlists (the watchdog) is served correctly by the reference form; one that
// needs them could not have read them anyway.
//
// The size is the reply as that reader would get it: the reference-form
// snapshot, which is small and already in hand, plus the stored length of
// every document the inline form carries instead (counted once per place it
// appears), plus the envelope around the snapshot. The reference objects the
// inline form leaves out are counted too, so the estimate errs high by a few
// hundred bytes, never low. Anything that still fits 4 MiB stays inline, as a
// released version 1 reader requires: it refuses the reference form.
constexpr size_t released_frame_bytes = 4 * 1024 * 1024;
// The largest envelope around a snapshot: a hello result (capabilities,
// limits) or an event header, with room to spare.
constexpr size_t envelope_bytes = 16 * 1024;
Json Protocol::snapshot_for(const Connection& connection) const {
  auto references = playback_.snapshot(true);
  if (connection.version >= 2) return references;
  const size_t inline_size = references.dump().size() + playback_.inline_document_bytes() + envelope_bytes;
  return inline_size > released_frame_bytes ? references : playback_.snapshot(false);
}
Admission admit_frame(std::string_view body) {
  Admission admission;
  try { admission.request = parse(body); }
  catch (const Error& e) {
    admission.reply = Json{{"v", 1}, {"id", nullptr}, {"error", {{"code", e.code}, {"message", e.what()}}}};
    return admission;
  }
  auto& request = admission.request;
  if (!request.is_object() || !request.contains("method") || !request["method"].is_string()) return admission;
  const auto& method = request["method"].get_ref<const std::string&>();
  // The methods whose params carry a whole playlist. playback.update carries
  // items only; its document is built from the current one on the host loop.
  if (method != "playback.replace" && method != "schedule.set" && method != "boot.set") return admission;
  if (!request.contains("params") || !request["params"].is_object()) return admission;
  auto& params = request["params"];
  if (!params.contains("playlist") || !params["playlist"].is_object() || Documents::is_reference(params["playlist"])) return admission;
  // boot.set and schedule.set ignore the playlist of a clear; leave it alone.
  if (params.contains("clear") && params["clear"].is_boolean() && params["clear"].get<bool>()) return admission;
  auto document = build_document(std::move(params["playlist"]));
  params["playlist"] = {{"ref", document->digest}};
  try {
    validate_playlist_document(document->json, false, document->text.size());
    document->validated = true;
  } catch (const Error&) {
  } catch (const Json::exception&) {
    // Left unmarked either way: the command validates it again and reports
    // the same failure, in its usual place among its other checks.
  }
  admission.document = std::move(document);
  return admission;
}
Json Protocol::receive(Connection& connection, const Json& r, const Admission* admission) {
  Json id = nullptr;
  try {
    fields(r, {"v", "id", "method", "params", "instance", "generation", "ifRevision", "deadlineMs", "key"});
    id = string_field(r, "id", 64);
    require(r.contains("v") && r["v"].is_number_integer() && r["v"] == 1, "version_mismatch", "Supported protocol major: 1");
    auto method = string_field(r, "method", 64);
    const auto p = r.value("params", Json::object());
    require(p.is_object(), "invalid_params", "params must be an object");
    Json result;
    if (method == "hello") {
      fields(p, {"client", "versions"});
      auto client = string_field(p, "client", 64);
      require(p.contains("versions") && p["versions"].is_array() && !p["versions"].empty() && p["versions"].size() <= 16, "version_mismatch", "Supply supported protocol versions");
      // Select the highest version both sides support. A caller that lists
      // only 1 (every released controld) gets exactly the version 1 protocol.
      int selected = 0;
      for (const auto& v : p["versions"]) {
        require(v.is_number_integer() && v > 0 && v <= 65535, "version_mismatch", "Protocol versions must be positive integers");
        if (v == 1 || v == 2) selected = std::max(selected, v.get<int>());
      }
      require(selected != 0, "version_mismatch", "No common protocol version");
      connection.client = std::move(client);
      connection.negotiated = true;
      connection.version = selected;
      result = {{"version", selected}, {"instance", playback_.instance()}, {"maxFrameBytes", max_frame}, {"receiptWindow", 1024},
                // The playlist caps, for the caller to enforce and advertise
                // (feral-file/feral-file#3597, step 3). A caller that does not
                // know the member ignores it.
                {"limits", {{"playlistItems", max_playlist_items}, {"playlistBytes", max_playlist_bytes}}},
                {"capabilities", {"playback", "playback.update.v1", "presentation.v1", "settings", "overlays", "overlay.setup.v1", "offlineCapture.v1", "history", "schedule", "input", "snapshots"}}, {"snapshot", snapshot_for(connection)}};
      if (artwork_permissions_) result["capabilities"].push_back("artworkPermissions.v1");
      if (offline_capsules_) result["capabilities"].push_back("offlineCapsule.v1");
      if (clear_cache_) result["capabilities"].push_back("artworkCache.clear.v1");
    } else {
      require(connection.negotiated, "not_negotiated", "Send hello first");
      if (method == "artworkPermissions.get" || method == "artworkPermissions.set")
        require(artwork_permissions_, "unsupported", "This backend cannot enforce artwork permissions");
      const bool query = method == "state.get" || method == "health.get" || method == "history.list" || method == "history.resolve" || method == "artworkPermissions.get" || method == "policy.get" || method == "state.subscribe" || method == "playlist.get";
      require(r.contains("deadlineMs") && r["deadlineMs"].is_number_integer(), "invalid_params", "deadlineMs is required");
      auto deadline = r["deadlineMs"].get<int64_t>(); auto now = wall_ms();
      require(deadline >= now && deadline <= now + 30000, "deadline_exceeded", "Deadline expired or exceeds 30 seconds");
      std::string receipt_key, fingerprint;
      if (!query) {
        require(r.value("instance", "") == playback_.instance(), "stale_instance", "Runtime restarted; negotiate and reconcile before retrying");
        auto key = string_field(r, "key", 64);
        receipt_key = Json::array({connection.client,key}).dump();
        // An admitted request names its playlist by reference. Mark it, so a
        // caller's frame that spells out the same reference is a different
        // operation and cannot collect this request's receipt.
        fingerprint = request_fingerprint(r) + (admission && admission->document ? ":document" : "");
        auto prior = receipts_.find(receipt_key);
        if (prior != receipts_.end()) {
          require(prior->second.fingerprint == fingerprint, "idempotency_conflict", "Key reused with a different operation");
          auto response = prior->second.response; response["id"] = id; return response;
        }
        require(r.contains("generation") && r["generation"].is_number_unsigned() && r["generation"].get<uint64_t>() == playback_.generation(), "stale_generation", "Playback generation changed");
        if (r.contains("ifRevision")) require(r["ifRevision"].is_number_unsigned() && r["ifRevision"].get<uint64_t>() == playback_.revision(), "stale_revision", "State changed; reconcile snapshot");
      }
      if (method == "state.subscribe") {
        fields(p, {}); connection.subscribed = true; connection.last_event = playback_.revision();
        result = {{"snapshot", snapshot_for(connection)}, {"cursor", connection.last_event}};
      } else if (method == "state.get" || method == "health.get") {
        // Answered here, not in Playback::command, because the form of a
        // snapshot belongs to the connection that asked for it.
        fields(p, {});
        result = snapshot_for(connection);
      } else if (method == "playlist.get") {
        require(connection.version >= 2, "unsupported", "playlist.get requires protocol version 2");
        fields(p, {"digest"});
        const auto digest = string_field(p, "digest", 64);
        auto document = playback_.playlist_for(digest);
        // The document a reference named can be replaced before the caller
        // asks for it. The caller reads a fresh snapshot and uses its digest.
        require(static_cast<bool>(document), "unknown_playlist", "No held playlist has this digest");
        result = {{"digest", digest}, {"playlist", document->json}};
      } else if (method == "artworkCache.clear") {
        fields(p, {});
        require(static_cast<bool>(clear_cache_), "unsupported", "This backend cannot clear artwork cache");
        clear_cache_();
        result = {{"outcome", "applied"}, {"generation", playback_.generation()}, {"revision", playback_.revision()}};
      } else {
        if (method == "input.dispatch") require(input_connection_.empty() || input_connection_ == connection.token, "input_busy", "Another connection owns input");
        // An admitted request names its playlist by reference: hold the
        // document before the command resolves it.
        const bool admitted = admission && admission->document;
        // A version 1 connection receives every playlist whole in each
        // snapshot, in frames its released peer caps at 4 MiB. Hold it to the
        // caps that peer was built for, so a cast it makes can never produce
        // a snapshot it cannot read.
        if (admitted && connection.version < 2)
          require(admission->document->text.size() <= released_playlist_bytes &&
                      (!admission->document->validated || admission->document->json["items"].size() <= released_playlist_items),
                  "playlist_invalid", "Playlist exceeds what protocol version 1 carries (4096 items, 1 MiB)");
        // A refresh carries items, not a document, and the document it makes
        // keeps the current one's other members: hold the items to the same
        // caps, with the rest bounded by the 1 MiB the current one already met.
        if (connection.version < 2 && method == "playback.update" && p.contains("items") && p["items"].is_array())
          require(p["items"].size() <= released_playlist_items && p["items"].dump().size() <= released_playlist_bytes,
                  "playlist_invalid", "Playlist exceeds what protocol version 1 carries (4096 items, 1 MiB)");
        if (admitted) playback_.admit(admission->document);
        result = playback_.command(method, p, admitted);
        if (method == "input.dispatch") input_connection_ = p.value("kind", "") == "releaseAll" ? "" : connection.token;
      }
      Json response = {{"v", 1}, {"id", id}, {"result", result}};
      if (!query) {
        const auto bytes = fingerprint.size() + response.dump().size();
        while (!receipt_order_.empty() && (receipts_.size() >= 1024 || receipt_bytes_ + bytes > 8 * max_state_bytes)) {
          const auto& oldest = receipts_.at(receipt_order_.front());
          receipt_bytes_ -= oldest.fingerprint.size() + oldest.response.dump().size();
          receipts_.erase(receipt_order_.front()); receipt_order_.pop_front();
        }
        receipts_.emplace(receipt_key, Receipt{fingerprint, response}); receipt_order_.push_back(receipt_key);
        receipt_bytes_ += bytes;
      }
      return response;
    }
    return {{"v", 1}, {"id", id}, {"result", result}};
  } catch (const Error& e) {
    return {{"v", 1}, {"id", id}, {"error", {{"code", e.code}, {"message", e.what()}}}};
  } catch (const Json::exception&) {
    return {{"v", 1}, {"id", id}, {"error", {{"code", "invalid_params"}, {"message", "Invalid field type or numeric range"}}}};
  }
}
void Protocol::disconnected(const Connection& connection) {
  if (input_connection_ == connection.token) { playback_.release_input(); input_connection_.clear(); }
}
std::optional<Json> Protocol::event(Connection& connection) {
  if (!connection.subscribed || connection.last_event == playback_.revision()) return std::nullopt;
  auto prior = connection.last_event; connection.last_event = playback_.revision();
  // Every event is a complete snapshot. Coalescing can skip revisions without
  // losing state; consumers detect that via previous and never apply a delta.
  return Json{{"v", 1}, {"event", "state"}, {"previous", prior}, {"cursor", connection.last_event}, {"snapshot", snapshot_for(connection)}};
}
}
