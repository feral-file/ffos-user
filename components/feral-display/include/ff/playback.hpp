#pragma once
#include "ff/documents.hpp"
#include "ff/store.hpp"
#include <functional>
#include <optional>
#include <set>

namespace ff {
struct Occurrence {
  std::string id;
  Json item;
  Json display;
  int index = 0;
  uint64_t generation = 0;
  std::string stage = "loading";
  std::string error;
  bool navigation_committed = false;
  Json defaults = Json::object();
  std::string context = "curated", playlist_title, curator;
  // Retain the admitted document for the lifetime of this occurrence. A new
  // cast can load while this occurrence is still on screen. Shared with the
  // playback state, never copied: read it through playlist().
  DocumentPtr document;
  std::string playlist_url;
  // Stable across source refreshes; changes for an explicit cast. Unlike the
  // command generation this identifies outgoing occurrences of this cast.
  std::string cast_id;
  bool frame_available = false; // Host capture evidence, never persisted.
  Json adjustment = Json::object();
  uint64_t display_revision = 1;
  bool autoplay_hold = false;
  // The document, or null when the occurrence has none (a host decoration).
  const Json& playlist() const {
    static const Json none = nullptr;
    return document ? document->json : none;
  }
};

// Only socket admission can author a plan. Legacy storage and publisher
// extensions are untrusted even when they use the same field names.
void strip_playback_plan(Json& playlist);

// The checks a playlist must pass to be cast. Pure: it reads only its
// arguments, so admission may run it off the host loop. `serialized_bytes` is
// the length of the document's compact JSON, which the caller already has.
void validate_playlist_document(const Json& playlist, bool restoring, size_t serialized_bytes);

// Called only on the host event loop. The renderer consumes desired() and
// returns occurrence-scoped observations; it never receives command authority.
class Playback {
 public:
  explicit Playback(Store& store);
  // With `admitted`, params may name a playlist by reference: the caller
  // passed the document to admit() first. Only the protocol layer does, for a
  // document it parsed and validated off the host loop.
  Json command(std::string_view method, const Json& params, bool admitted = false);
  // Holds a document for the command that follows and returns its reference.
  // When admission validated it, that command does not validate it again,
  // even if an older copy with the same bytes (restored from disk, so never
  // validated for a live cast) is the one held.
  Json admit(const DocumentPtr& document) {
    admitted_valid_ = document->validated ? document->digest : std::string();
    return documents_.intern(document);
  }
  void import_legacy(const Json& records);
  void system_boot(const std::string& id);
  // With `references`, each playlist document is replaced by a reference
  // (digest, id, item count, byte length); see protocol/README.md, version 2.
  Json snapshot(bool references = false) const;
  // The bytes the playlist documents add to a snapshot with references off:
  // what a version 1 reader receives inline. Measured from each document's
  // stored text, so nothing is serialized to find out.
  size_t inline_document_bytes() const;
  // The held document a reference-form snapshot named by `digest`, or null.
  DocumentPtr playlist_for(const std::string& digest) const;
  // The document behind a state slot (state()["playlist"], or "playlist"
  // inside "cohortPlan", "pendingUpdate", "boot" and "schedule"), which holds
  // a reference in memory; null stays null.
  const Json& document(const Json& slot) const { return documents_.resolve(slot); }
  void tick(int64_t monotonic_ms, int64_t wall_time_ms);
  // Bytes arrived for a work that has no frame yet; extends its load deadline.
  void progress(const std::string& occurrence);
  // The offline store does not hold the work's copy yet (media_kind.hpp,
  // virtual_cache_source); called each time the host looks. Holds the load
  // deadlines, and lets tick() move on to a work that is ready.
  void awaiting_local(const std::string& occurrence);
  void local_found(const std::string& occurrence);
  bool awaiting_local() const { return local_wait_started_.has_value(); }
  // Answers whether the store holds the copy of a virtual source.
  void set_local_ready(std::function<bool(const std::string&)> ready) { local_ready_ = std::move(ready); }
  void committed(const std::string& occurrence);
  void frame_ready(const std::string& occurrence);
  void presented(const std::string& occurrence);
  void composed(const std::string& occurrence, uint64_t display_revision,
                const Json* transition_stage = nullptr);
  void failed(const std::string& occurrence, std::string reason);
  void ended(const std::string& occurrence);
  const std::optional<Occurrence>& desired() const { return selected_; }
  const std::optional<Occurrence>& visible() const { return presented_; }
  const Json& artwork_sources() const { return artwork_sources_; }
  const Json& global_policy() const { return global_policy_; }
  // Playlist slots hold references, not documents: read one with document().
  const Json& state() const { return state_; }
  uint64_t generation() const { return generation_; }
  uint64_t revision() const { return revision_; }
  // With an occurrence, includes the decoder's initial presentation hold.
  // Without one, reports the user's pause/autoplay intent for status.
  bool media_paused(const std::string& occurrence = {}) const;
  const std::string& instance() const { return instance_; }
  bool online() const { return online_; }
  bool connectivity_known() const { return connectivity_known_; }
  bool offline_playback_degraded() const;
  bool thermal_hold() const { return thermal_hold_; }
  bool service_failure() const { return service_failure_; }
  bool offline_capture_active() const { return offline_capture_active_; }
  Json overlay() const;
  // Whether the bundled setup artwork may fill an otherwise empty screen. It
  // follows the stored setup request, not overlay(): narration that paints no
  // panel still keeps the artwork on a unit with nothing saved to play.
  bool setup_active() const;
  const Json& composition() const { return composition_; }
  bool composition_pending() const {
    return presented_ && !composition_.is_null() &&
           composition_.value("occurrence", "") == presented_->id &&
           (transition_stage_ || composed_display_revision_ != presented_->display_revision);
  }
  const std::string& storage_error() const { return storage_error_; }
  const std::string& recovery_error() const { return recovery_error_; }
  const Json& presentation_failure() const { return presentation_failure_; }
  void set_input_handler(std::function<void(const Json&)> fn) { input_ = std::move(fn); }
  // Where superseded documents are freed. Without one they are freed on the
  // host loop, which is right for a test and wrong for a 16 MiB playlist.
  void set_document_disposer(std::function<void(std::vector<DocumentPtr>)> fn) { dispose_ = std::move(fn); }
  void set_seek_handler(std::function<void(const std::string&, double)> fn) { seek_ = std::move(fn); }
  bool display_rejected() const { return rejection_until_ != 0 && rejection_generation_ == generation_; }
  Json runtime_notice() const { return selected_&&!runtime_notice_.is_null()&&runtime_notice_.value("occurrence","")==selected_->id?runtime_notice_:Json(nullptr); }
  void runtime_notice(const std::string& id,const std::string& message);
  void packaged_engine(const Json& info) { packaged_engine_ = engine_status_ = info; ++revision_; }
  void engine_status(const std::string& occurrence, const Json& info) {
    if (selected_ && selected_->id == occurrence) { engine_status_ = info; ++revision_; }
  }
  void media_status(const std::string& occurrence, const Json& status);
  // Live-observed network resources from an online web artwork load, reported
  // once after the work settles so controld can cache it offline without
  // spawning a second headless browser.
  void live_observed(const std::string& occurrence, const std::string& source, Json resources,
                     bool incomplete = false, const std::string& entry = {});
  void release_input();
  void defer_input_release(bool defer);
 private:
  void import_legacy_cast(const Json& cast);
  // command() without its entry checks; params may carry a document reference.
  Json dispatch(std::string_view method, const Json& params);
  Store& store_;
  Json state_;
  Json global_policy_;
  Json artwork_sources_ = Json::object();
  std::string instance_ = uuid();
  std::string cast_id_ = uuid();
  uint64_t generation_ = 1, revision_ = 1;
  std::optional<Occurrence> selected_, presented_;
  Json overlay_ = nullptr;
  // feral-file#3658: ephemeral real-player offline capture state (never
  // persisted to SQLite). Preempted immediately by any owner playback command
  // and bounded by a host-enforced lease if controld crashes or restarts.
  static constexpr int64_t offline_capture_lease_ms = 180000;
  bool offline_capture_active_ = false;
  Json offline_capture_overlay_ = nullptr;
  std::optional<int64_t> offline_capture_started_at_;
  std::optional<bool> offline_capture_saved_autoplay_hold_;
  // feral-file#3635: an automatic offline Wi-Fi join QR displays for one minute
  // from the first passive softap_qr of the offline episode, then clears over a
  // ready work and stays cleared across SoftAP recheck blinks until online or
  // an explicit setup request.
  static constexpr int64_t passive_softap_display_ms = 60000;
  std::optional<int64_t> passive_softap_started_at_;
  bool passive_softap_cleared_ = false;
  bool online_ = false, connectivity_known_ = false;
  // Set while online is only assumed because controld never reported.
  bool connectivity_assumed_ = false;
  int64_t started_at_ = 0;
  bool thermal_hold_ = false, service_failure_ = false;
  bool eos_pending_ = false;
  int64_t now_ = 0, selected_at_ = 0, progress_at_ = 0, presented_at_ = 0, pause_at_ = 0;
  // Start of the current slot when it differs from the renderer's own start:
  // a slot already shown keeps its pacing while connectivity replaces the
  // renderer, and a slot repeated on the same renderer restarts its pacing.
  // presented_at_ still tracks the actual renderer.
  std::optional<int64_t> offline_slot_started_at_;
  // Since when the selected work waits for its copy, and the next look for
  // another work to show meanwhile.
  std::optional<int64_t> local_wait_started_;
  int64_t local_scan_at_ = 0;
  std::function<bool(const std::string&)> local_ready_;
  // Works given up on because their copy never came, not because they failed
  // to play: these are worth another try once it does. By the source they load
  // from, because a refresh moves and removes items.
  std::set<std::string> unarrived_works_;
  // Selects the next item that can load now. wrap ignores "loop: none".
  bool select_ready(bool wrap = false);
  bool clock_started_ = false;
  int64_t rejection_until_ = 0;
  uint64_t rejection_generation_ = 0;
  int64_t wall_now_ = 0;
  std::function<void(const Json&)> input_;
  enum class InputRelease { immediate, deferred, pending };
  InputRelease input_release_ = InputRelease::immediate;
  std::function<void(const std::string&, double)> seek_;
  Json media_status_ = nullptr;
  Json live_observed_ = nullptr;
  Json engine_status_ = nullptr, packaged_engine_ = nullptr;
  Json runtime_notice_ = nullptr;
  Json presentation_failure_ = nullptr;
  Json composition_ = nullptr;
  uint64_t composition_revision_ = 0;
  uint64_t composed_display_revision_ = 0;
  bool transition_stage_ = false;
  int64_t media_status_at_ = 0;
  std::string storage_error_;
  int64_t storage_retry_at_ = 0;
  // Retry budget belongs to one selection, not one renderer. Short-lived
  // successful frames cannot hide a crash loop by replenishing it.
  std::set<int> exhausted_items_;
  unsigned recovery_attempt_ = 0;
  int64_t recovery_at_ = 0;
  std::string recovery_error_, recovery_occurrence_;
  // Every playlist document the state refers to, held once (documents.hpp).
  // state_ and every `next` built from it hold references, so copying a state
  // copies no document.
  Documents documents_;
  std::function<void(std::vector<DocumentPtr>)> dispose_;
  // Digest admit() vouched for; cleared when the command it preceded ends.
  std::string admitted_valid_;
  const Json& doc(const Json& slot) const { return documents_.resolve(slot); }
  // Replaces each document a state holds inline with its reference.
  void intern_documents(Json& state);
  // Drops documents no state slot refers to. Called only between operations:
  // code inside one may still hold references into a superseded document.
  void sweep_documents();
  // The state as it is saved: compact JSON with every document in place.
  std::string serialized(const Json& state) const;
  // Saves a state whose slots hold references, in the layout it needs
  // (store.hpp). Throws on failure; state_ is not touched.
  void write(const Json& state);
  // Holds every document a loaded state refers to (reference layout).
  void load_documents(const Json& state);
  int prepare_replace(Json& next,const Json& params);
  void clear_recovery();
  void finish_offline_capture(bool restore_selection);
  void persist(Json next);
  void select(bool recovering = false, bool skipping_failure = false);
  bool showing(int index) const;
  static bool same_publisher_item(const Json& a, const Json& b);
  bool adopt_presented();
  bool waiting_for_refresh_activation() const;
  void advance(bool skipping_failure = false, bool source_ended = false);
  void execute_schedule(int64_t wall_time_ms);
  void replace(Json& next, const Json& params);
  bool held_slot_blocked(const Json& playlist, int index, const Json& state) const;
  bool refresh_blocks(const Occurrence& occurrence, const Json& items, const Json& policy) const;
  void refresh_boot(Json& next, const Json& old_playlist, const Json& refreshed,
                    const std::string& context, const Json& plan);
  Json update_playlist(const Json& params,const Json& plan = nullptr);
  bool apply_pending_update(std::optional<int> requested_slot = std::nullopt);
  void update_order(Json& next, int index) const;
  void refresh_display(Occurrence& occurrence);
  bool allowed(const Json& item, const Json& state) const;
  void validate_playlist(const Json& playlist, bool restoring = false) const;
  // Validates the document a cast's slot names, unless admission already did.
  void validate_cast(const Json& slot) const;
  void validate_state() const;
  double duration() const;
};
}
