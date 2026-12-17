#include "ff/media_kind.hpp"
#include "ff/playback.hpp"
#include "ff/input.hpp"
#include "ff/overlay.hpp"
#include "ff/display.hpp"
#include "ff/sha256.hpp"
#include <algorithm>
#include <cmath>
#include <iostream>
#include <chrono>
#include <numeric>
#include <random>

namespace ff {
namespace {
Json occurrence_json(const std::optional<Occurrence>& occurrence) {
  if (!occurrence) return nullptr;
  const auto& o = *occurrence;
  return {{"id", o.id}, {"generation", o.generation}, {"index", o.index}, {"item", o.item},
          {"castId", o.cast_id}, {"display", o.display}, {"displayRevision",o.display_revision}, {"stage", o.stage}, {"error", o.error}, {"navigationCommitted", o.navigation_committed},
          {"context",o.context},{"exhibition",o.playlist_title},{"curator",o.curator}};
}
bool boolean(const Json& p, const char* field) {
  require(p.contains(field) && p[field].is_boolean(), "invalid_params", std::string("Expected boolean: ") + field);
  return p[field].get<bool>();
}
void optional_text(const Json& p,const char* key,size_t limit=4096){
  if(p.contains(key))require(p[key].is_string()&&p[key].get_ref<const std::string&>().size()<=limit,
    "playlist_invalid",std::string("Invalid text field: ")+key);
}
void validate_display(const Json& p, bool restoring = false){
  require(p.is_object(),"playlist_invalid","Display must be an object");
  if(p.contains("userOverrides")){
    const auto& value=p.at("userOverrides");
    require(value.is_boolean() || (value.is_object() && std::all_of(value.begin(),value.end(),
      [](const Json& field){return field.is_boolean();})),"playlist_invalid","Invalid display override permissions");
  }
  if(p.contains("loop"))require(p["loop"].is_boolean(),"playlist_invalid","loop must be boolean");
  // Older hosts treated the lowercase field as unknown, including in history.
  if(!restoring && p.contains("autoplay"))require(p["autoplay"].is_boolean(),"playlist_invalid","autoplay must be boolean");
  if(p.contains("scaling"))require(p["scaling"]=="fit"||p["scaling"]=="fill"||p["scaling"]=="stretch"||p["scaling"]=="auto","playlist_invalid","Invalid display scaling");
  if(p.contains("imageRendering"))require(p["imageRendering"]=="auto" || p["imageRendering"]=="pixelated","playlist_invalid","Invalid image rendering");
  optional_text(p,"background",64);
  if(p.contains("background"))display_color(p["background"].get<std::string>());
  if(p.contains("margin")){
    if(p["margin"].is_number())require(p["margin"].get<double>()<=16384,"playlist_invalid","Authored pixel margin exceeds 16384");
    display_bounds(p,1920,1080);
  }
}
void validate_metadata(const Json& p){
  require(p.is_object(),"playlist_invalid","Metadata must be an object");
  optional_text(p,"title");
  if(p.contains("artists")){
    require(p["artists"].is_array()&&p["artists"].size()<=128,"playlist_invalid","Invalid artists");
    for(const auto& artist:p["artists"]){
      require(artist.is_string()||artist.is_object(),"playlist_invalid","Invalid artist");
      if(artist.is_object())optional_text(artist,"name");
      else require(artist.get_ref<const std::string&>().size()<=4096,"playlist_invalid","Artist name too long");
    }
  }
}
void validate_layer(const Json& p, bool restoring){
  require(p.is_object(),"playlist_invalid","Manifest/defaults/override must be an object");
  if(p.contains("display"))validate_display(p["display"], restoring);
  if(p.contains("metadata"))validate_metadata(p["metadata"]);
  if(p.contains("controls")){
    require(p["controls"].is_object(),"playlist_invalid","Manifest controls must be an object");
    if(p["controls"].contains("display"))validate_display(p["controls"]["display"], restoring);
  }
}
void validate_settings(const Json& p) {
  fields(p, {"scaling", "tombstone", "transitionMs", "durationSeconds", "margin", "background", "rotation", "volume", "muted", "framing"});
  if (p.contains("scaling")) require(p["scaling"] == "fit" || p["scaling"] == "fill" || p["scaling"] == "stretch" || p["scaling"] == "auto", "invalid_params", "Unknown scaling");
  if (p.contains("tombstone")) require(p["tombstone"] == "timed" || p["tombstone"] == "on" || p["tombstone"] == "off", "invalid_params", "Unknown label mode");
  for (const auto* key : {"transitionMs", "durationSeconds", "margin", "volume"}) {
    if (!p.contains(key) || (std::string(key) == "durationSeconds" && p[key].is_null())) continue;
    require(p[key].is_number() && p[key].get<double>() >= 0 && p[key].get<double>() <= 86400000, "invalid_params", "Invalid numeric setting");
  }
  if (p.contains("transitionMs")) require(p["transitionMs"].get<double>() <= 5000, "invalid_params", "Transition exceeds 5 seconds");
  if (p.contains("durationSeconds") && !p["durationSeconds"].is_null()) require(p["durationSeconds"].get<double>() > 0, "invalid_params", "Default duration must be positive or null for auto");
  if (p.contains("volume")) require(p["volume"].get<double>() <= 1, "invalid_params", "Volume must be 0..1");
  if (p.contains("muted")) boolean(p, "muted");
  if (p.contains("rotation")) require(p["rotation"] == 0 || p["rotation"] == 90 || p["rotation"] == 180 || p["rotation"] == 270, "invalid_params", "Invalid rotation");
  if (p.contains("background")) {
    auto c = string_field(p, "background", 9);
    require(c.size() == 7 && c[0] == '#' && c.find_first_not_of("0123456789abcdefABCDEF", 1) == std::string::npos, "invalid_params", "Background must be #RRGGBB");
  }
  if (p.contains("framing")) require(p["framing"]=="artwork"||p["framing"]=="fit"||p["framing"]=="fill", "invalid_params", "Framing must be artwork, fit or fill");
}
// `playlist` is the plan's document, resolved by the caller: a plan holds a
// reference to it once interned (documents.hpp).
void validate_plan(const Json& plan, const Json& playlist) {
 fields(plan,{"playlist","context","playlistUrl","activationTimes","activeAt","started"});
 require(plan.contains("playlist")&&playlist.is_object()&&playlist.contains("items"),"invalid_params","Missing schedule playlist");
 const auto& times=plan.at("activationTimes");
 require(times.is_array()&&times.size()==playlist["items"].size(),"invalid_params","activationTimes must match items");
 for(const auto& t:times)require(t.is_null()||t.is_number_integer(),"invalid_params","Invalid activation time");
 require(plan.value("context","curated")=="curated"||plan.value("context","curated")=="personal","invalid_params","Invalid schedule context");
 optional_text(plan,"playlistUrl",16384);
 if(plan.contains("started"))boolean(plan,"started");
 if(plan.contains("activeAt"))require(plan["activeAt"].is_null()||plan["activeAt"].is_number_integer(),"invalid_params","Invalid active cohort");
}
// The state slots that hold a playlist document. One list, so interning,
// sweeping and saving can never disagree about where documents live.
constexpr const char* nested_document_slots[] = {"cohortPlan", "pendingUpdate", "boot", "schedule"};
template <typename State, typename Visit>
void each_document_slot(State& state, Visit visit) {
  if (state.contains("playlist")) visit(state["playlist"]);
  for (auto key : nested_document_slots)
    if (state.contains(key) && state[key].is_object() && state[key].contains("playlist")) visit(state[key]["playlist"]);
}
// The latest activation time at or before the wall clock, or null before the first.
Json active_cohort(const Json& plan,int64_t wall) {
 Json active=nullptr;
 for(const auto& t:plan["activationTimes"])if(!t.is_null()&&t.get<int64_t>()<=wall&&(active.is_null()||t.get<int64_t>()>active.get<int64_t>()))active=t;
 return active;
}
// The plan's document narrowed to the items eligible at `wall`. `source` is
// that document, resolved by the caller. Built member by member so the full
// item list is never copied only to be replaced.
Json cohort(const Json& plan,const Json& source,int64_t wall,Json& active) {
 active=active_cohort(plan,wall);
 Json playlist=Json::object();
 for(auto it=source.begin();it!=source.end();++it)if(it.key()!="items")playlist[it.key()]=it.value();
 playlist["items"]=Json::array();
 for(size_t i=0;i<plan["activationTimes"].size();++i){const auto& t=plan["activationTimes"][i];if(t.is_null()||(!active.is_null()&&t==active))playlist["items"].push_back(source["items"][i]);}
 return playlist;
}

}
Playback::Playback(Store& store) : store_(store), state_(store.load()) {
  load_documents(state_);
  // Validate before exposing a socket. Corruption must not start an empty cast.
  auto expected = initial_state();
  for (auto it = expected.begin(); it != expected.end(); ++it)
    require(state_.contains(it.key()) && (it.value().is_null() || (it.value().is_number_integer() && state_[it.key()].is_number_integer()) || state_[it.key()].type() == it.value().type()), "storage_corrupt", "Invalid persistent state field: " + it.key());
  // A state saved in the released layout carries its documents inline. Intern
  // them before select(): a restored occurrence shares the playlist's
  // document.
  intern_documents(state_);
  // Older hosts accepted arbitrary publisher extensions. Only trust plans
  // whose exact document was recorded by a plan-aware writer outside DP-1.
  const auto trusted = state_.value("planDocuments", Json::object());

  each_document_slot(state_, [&](Json& slot) {
    const auto document = documents_.of(slot);
    if (!document || trusted.contains(document->digest)) return;
    if (!document->json.contains("items") || !document->json["items"].is_array()) return;
    const auto& items = document->json.at("items");
    if (!document->json.contains("ffPlanV1") && std::none_of(items.begin(), items.end(),
        [](const Json& item) { return item.contains("ffWorkV1"); })) return;
    auto legacy = document->json;
    strip_playback_plan(legacy);
    slot = documents_.intern(std::move(legacy));
  });
  if (!state_["playlist"].is_null()) validate_playlist(doc(state_["playlist"]), true);
  validate_settings(state_["settings"]);
  validate_state();
  if(state_.contains("cohortPlan")&&!state_["cohortPlan"].is_null()) { const auto& planned=doc(state_["cohortPlan"]["playlist"]);validate_plan(state_["cohortPlan"],planned);validate_playlist(planned, true); }
  if(state_.contains("pendingUpdate")&&!state_["pendingUpdate"].is_null()){
    const auto& pending=state_["pendingUpdate"];
    fields(pending,{"id","playlist","context"});string_field(pending,"id",64);
    require(pending.contains("playlist"),"storage_corrupt","Pending refresh has no playlist");
    validate_playlist(doc(pending["playlist"]), true);
    require(pending.value("context","")=="curated"||pending.value("context","")=="personal","storage_corrupt","Invalid pending refresh context");
  }
  if(state_.contains("updateOutcome")&&!state_["updateOutcome"].is_null()){
    const auto& outcome=state_["updateOutcome"];
    fields(outcome,{"id","outcome","contentBlocked"});string_field(outcome,"id",64);
    require(outcome.value("outcome","")=="deferred"||outcome.value("outcome","")=="applied"||outcome.value("outcome","")=="failed","storage_corrupt","Invalid playlist refresh outcome");
    require(outcome.contains("contentBlocked")&&outcome["contentBlocked"].is_boolean(),"storage_corrupt","Invalid playlist refresh policy result");
  }
  // Schema-v1 settings are optional overrides. Materialize known defaults in
  // snapshots without resetting any saved value or requiring an eager write.
  auto settings = expected["settings"]; settings.update(state_["settings"]); state_["settings"] = std::move(settings);
  bool policy_moved = false;
  global_policy_ = store_.load_global_policy(state_, policy_moved);
  // The policy migration took a member out of the state; save it without it.
  if (policy_moved) write(state_);
  if (!state_["stopped"].get<bool>() && !state_["sleeping"].get<bool>()) select();
}
void Playback::validate_state() const {
  require(state_["context"]=="curated"||state_["context"]=="personal","storage_corrupt","Invalid stored content context");
  require(state_["loop"]=="none"||state_["loop"]=="one"||state_["loop"]=="playlist","storage_corrupt","Invalid stored loop mode");
  require(state_["index"].is_number_integer()&&state_["index"]>=0&&state_["index"]<static_cast<int64_t>(max_playlist_items),"storage_corrupt","Invalid stored index");
  const size_t count=state_["playlist"].is_null()?0:doc(state_["playlist"])["items"].size();
  require(count?state_["index"].get<size_t>()<count:state_["index"]==0,"storage_corrupt","Stored index is outside the playlist");
  require(state_["order"].size()==count,"storage_corrupt","Stored shuffle order does not match playlist");
  std::vector<bool> seen(count,false);
  for(const auto& index:state_["order"]){
    require(index.is_number_integer()&&index>=0&&index<count,"storage_corrupt","Invalid stored shuffle index");
    auto i=index.get<size_t>();require(!seen[i],"storage_corrupt","Repeated stored shuffle index");seen[i]=true;
  }
  if(state_.contains("playlistUrl"))require(state_["playlistUrl"].is_string()&&state_["playlistUrl"].get_ref<const std::string&>().size()<=16384,"storage_corrupt","Invalid stored playlist URL");
  const auto& policy=state_["policy"];
  fields(policy,{"version","showMatureContent","strictPersonal","blockUnratedCurated"});
  require(policy.contains("version")&&policy["version"].is_number_integer()&&policy["version"]==1,"storage_corrupt","Invalid stored content policy version");
  for(auto key:{"showMatureContent","strictPersonal","blockUnratedCurated"})boolean(policy,key);
  require(state_["history"].size()<=100&&state_["history"].dump().size()<=1024*1024,"storage_corrupt","Stored history exceeds bounds");
  std::vector<std::string> ids;
  for(const auto& record:state_["history"]){
    auto id=string_field(record,"recordId",64);
    require(std::find(ids.begin(),ids.end(),id)==ids.end(),"storage_corrupt","Duplicate history identity");ids.push_back(id);
    require(record.contains("playedAtMs")&&record["playedAtMs"].is_number_integer()&&record["playedAtMs"]>=0,"storage_corrupt","Invalid history timestamp");
    require(record.contains("item"),"storage_corrupt","History item is missing");
    validate_playlist({{"items",Json::array({record["item"]})}}, true);
    require(record.value("context","curated")=="curated"||record.value("context","curated")=="personal","storage_corrupt","Invalid history context");
    if(record.contains("defaults"))validate_layer(record["defaults"], true);
  }
  for(auto key:{"boot","schedule"}){
    const auto& entry=state_[key];if(entry.is_null())continue;
    fields(entry,{"playlist","context","atMs","clear","id","activationTimes","playlistUrl","index"});
    if(entry.contains("id"))string_field(entry,"id",64);
    require(entry.contains("playlist"),"storage_corrupt","Stored boot/schedule playlist is missing");validate_playlist(doc(entry["playlist"]), true);
    require(entry.value("context","curated")=="curated"||entry.value("context","curated")=="personal","storage_corrupt","Invalid boot/schedule context");
    if(std::string_view(key)=="schedule")require(entry.contains("atMs")&&entry["atMs"].is_number_integer()&&entry["atMs"]>0,"storage_corrupt","Invalid stored schedule time");
  }
  if(state_.contains("scheduleOutcome")&&!state_["scheduleOutcome"].is_null()){
    const auto& outcome=state_["scheduleOutcome"];
    fields(outcome,{"id","atMs","executedAtMs","instance","generation","outcome","error"});
    string_field(outcome,"id",64);string_field(outcome,"instance",64);
    for(auto key:{"atMs","executedAtMs","generation"})require(outcome.contains(key)&&outcome[key].is_number_integer()&&outcome[key]>=0,"storage_corrupt","Invalid scheduled outcome identity");
    require(outcome.value("outcome","")=="applied"||outcome.value("outcome","")=="failed","storage_corrupt","Invalid scheduled outcome");
    if(outcome["outcome"]=="failed"){
      require(outcome.contains("error"),"storage_corrupt","Missing scheduled error");fields(outcome["error"],{"code","message"});
      string_field(outcome["error"],"code",64);string_field(outcome["error"],"message",4096);
    }
  }
}
namespace {
Json playlist_reference(const DocumentPtr& document) {
  if (!document) return nullptr;
  const auto& json = document->json;
  const auto id = json.contains("id") && json["id"].is_string() ? json["id"].get<std::string>() : std::string();
  const size_t items = json.contains("items") && json["items"].is_array() ? json["items"].size() : 0;
  return {{"digest", document->digest}, {"id", id}, {"itemCount", items}, {"bytes", document->text.size()}};
}
}
void Playback::persist(Json next) {
  // Code may leave a derived document inline in a slot; the state itself
  // holds references only.
  intern_documents(next);
  next.erase("planDocuments");
  each_document_slot(next, [&](const Json& slot) {
    const auto document = documents_.of(slot);
    if (document && document->json.contains("ffPlanV1"))
      next["planDocuments"][document->digest] = true;
  });
  try { write(next); }
  catch(const Error& error) {
    storage_error_=error.what();storage_retry_at_=now_+5000;++revision_;
    throw;
  }
  state_=std::move(next);storage_error_.clear();storage_retry_at_=0;++revision_;
}
void Playback::write(const Json& state) {
  // The released layout while a released player could read every document;
  // the reference layout once one is larger than it accepts, or the state
  // with its documents inline would not fit one row (store.hpp).
  std::vector<DocumentPtr> documents;
  bool released = true;
  each_document_slot(state, [&](const Json& slot) {
    const auto document = documents_.of(slot);
    if (!document) return;
    documents.push_back(document);
    const auto& items = document->json["items"];
    if (document->text.size() > released_playlist_bytes || items.size() > released_playlist_items) released = false;
  });
  if (released) {
    auto text = serialized(state);
    if (text.size() <= max_state_bytes) { store_.save_text(text); return; }
  }
  store_.save_references(state.dump(), documents);
}
void Playback::load_documents(const Json& state) {
  each_document_slot(state, [&](const Json& slot) {
    if (!Documents::is_reference(slot)) return;
    const auto& digest = slot["ref"].get_ref<const std::string&>();
    if (documents_.find(digest)) return;
    const auto body = store_.load_document(digest);
    require(!body.empty(), "storage_corrupt", "A saved playlist reference names no stored document");
    const auto document = build_document(parse(body));
    require(document->digest == digest, "storage_corrupt", "A stored playlist does not match its digest");
    documents_.hold(document);
  });
}
void Playback::intern_documents(Json& state) {
  each_document_slot(state, [&](Json& slot) {
    if (slot.is_object() && !Documents::is_reference(slot)) slot = documents_.intern(std::move(slot));
  });
}
void Playback::sweep_documents() {
  std::vector<std::string> live;
  each_document_slot(state_, [&](const Json& slot) {
    if (Documents::is_reference(slot)) live.push_back(slot["ref"].get<std::string>());
  });
  // Always, not only when the table looks larger than the slot count: two
  // slots can name one document, so the counts say nothing about orphans.
  documents_.retain(live);
  // Freed off the host loop when the host gave somewhere to do it.
  auto unshared = documents_.take_unshared();
  if (!unshared.empty() && dispose_) dispose_(std::move(unshared));
}
// Byte-identical to dump() of the state with every document inline, which is
// the saved layout a released player reads. Each document's text was
// serialized when it was admitted, so a save serializes only the small state
// around it: at 16 MiB that serialization was two thirds of a state change
// (feral-file/feral-file#3597, step 3).
std::string Playback::serialized(const Json& state) const {
  std::string text = "{";
  // Appended in place: the text of a large document is never copied twice.
  const auto append_slot = [&](const Json& slot) {
    if (const auto document = documents_.of(slot)) text += document->text;
    else text += slot.dump();
  };
  for (auto it = state.begin(); it != state.end(); ++it) {
    if (text.size() > 1) text += ',';
    text += Json(it.key()).dump(); text += ':';
    const bool nested = std::find_if(std::begin(nested_document_slots), std::end(nested_document_slots),
                                     [&](const char* key) { return it.key() == key; }) != std::end(nested_document_slots);
    if (it.key() == "playlist") append_slot(it.value());
    else if (nested && it.value().is_object()) {
      text += '{';
      bool first = true;
      for (auto member = it.value().begin(); member != it.value().end(); ++member) {
        if (!first) text += ',';
        first = false;
        text += Json(member.key()).dump(); text += ':';
        if (member.key() == "playlist") append_slot(member.value());
        else text += member.value().dump();
      }
      text += '}';
    } else text += it.value().dump();
  }
  return text + '}';
}
DocumentPtr Playback::playlist_for(const std::string& digest) const {
  if (digest.empty()) return nullptr;
  if (auto held = documents_.find(digest)) return held;
  if (presented_ && presented_->document && digest == presented_->document->digest) return presented_->document;
  if (selected_ && selected_->document && digest == selected_->document->digest) return selected_->document;
  return nullptr;
}
bool Playback::allowed(const Json& item, const Json& s) const {
  if (s["policy"].value("showMatureContent", false) || (s["context"] == "personal" && !s["policy"].value("strictPersonal", false))) return true;
  auto rating = item.value("contentRating", "");
  if (rating == "mature") return false;
  return rating == "general" || s["context"] == "personal" || !s["policy"].value("blockUnratedCurated", false);
}
void Playback::validate_playlist(const Json& playlist, bool restoring) const {
  require(playlist.is_object() && playlist.contains("items") && playlist["items"].is_array(), "playlist_invalid", "Playlist must contain items");
  validate_playlist_document(playlist, restoring, playlist.dump().size());
}
void Playback::validate_cast(const Json& slot) const {
  const auto held = documents_.of(slot);
  if (!held) { validate_playlist(doc(slot)); return; }
  if (held->validated || held->digest == admitted_valid_) return;
  // Its text is already serialized: measure that, do not dump again.
  validate_playlist_document(held->json, false, held->text.size());
}
void validate_playlist_document(const Json& playlist, bool restoring, size_t serialized_bytes) {
  require(playlist.is_object() && playlist.contains("items") && playlist["items"].is_array(), "playlist_invalid", "Playlist must contain items");
  // The caps (json.hpp). hello reports them as `limits`, and feral-controld
  // advertises what it reads there, so there is no second copy to keep in step.
  require(playlist["items"].size() <= max_playlist_items, "playlist_invalid", "At most 10000 items are allowed");
  require(serialized_bytes<=max_playlist_bytes,"playlist_invalid","Playlist exceeds 16 MiB");
  // An item cannot be larger than the document that holds it, so a small
  // document needs no per-item serialization.
  const bool measure_items = serialized_bytes > 65536;
  for(auto key:{"id","title","curator","dpVersion","slug","created"})optional_text(playlist,key);
  const bool planned = playlist.contains("ffPlanV1");
  // The saved row and presentation history are also read by legacy peers.
  // Keep their admission checks even when execution uses a compiled plan.
  if(playlist.contains("defaults"))validate_layer(playlist["defaults"], restoring);
  for (const auto& item : playlist["items"]) {
    require(item.is_object(), "playlist_invalid", "Every item must be an object");
    require(!measure_items || item.dump().size()<=65536,"playlist_invalid","Artwork item exceeds 64 KiB");
    optional_text(item,"mimeType",256);
    for(auto key:{"id","title","slug","license","ref","refHash"})optional_text(item,key);
    if (item.contains("ffCapsuleId")) {
      const auto digest = string_field(item, "ffCapsuleId", 64);
      require(digest.size() == 64 && digest.find_first_not_of("0123456789abcdef") == digest.npos,
              "playlist_invalid", "Invalid offline capsule digest");
    }
    if (item.contains("ffLocalSource"))
      require(addressed_source(string_field(item, "ffLocalSource", 16384)), "playlist_invalid", "Invalid device-local source");
    auto source = string_field(item, "source", 16384);
    require(source.starts_with("https://") || source.starts_with("http://") || source.starts_with("data:") || source.starts_with("ipfs://") || source.starts_with("onchfs://") || (!local_artwork_name(source).empty() && native_media(item)), "playlist_invalid", "Unsupported artwork URL scheme");
    if (item.contains("contentRating")) require(item["contentRating"].is_string(), "playlist_invalid", "contentRating must be a string");
    if (item.contains("contentReasons")) {
      require(item["contentReasons"].is_array(), "playlist_invalid", "contentReasons must be an array");
      for (const auto& reason : item["contentReasons"]) require(reason.is_string(), "playlist_invalid", "contentReasons must contain strings");
    }
    if (planned) {
      require(item.contains("ffWorkV1") && item["ffWorkV1"].is_object(), "playlist_invalid", "Missing work plan");
      const auto& work = item["ffWorkV1"];
      require(work.contains("duration") && work["duration"].is_number() && work["duration"] >= 0 &&
              work.contains("display"), "playlist_invalid", "Invalid work plan");
      const auto& display = work["display"];
      validate_display(display);
      require(display.contains("userOverrides") && display["userOverrides"].is_boolean(),
              "playlist_invalid", "Missing override default");
      if (display.contains("overridePermissions")) {
        const auto& permissions = display["overridePermissions"];
        require(permissions.is_object() && std::all_of(permissions.begin(), permissions.end(),
                [](const Json& field) { return field.is_boolean(); }), "playlist_invalid", "Invalid field permissions");
      }
    }
    if (item.contains("duration")) require(item["duration"].is_number() && item["duration"].get<double>() >= 0, "playlist_invalid", "duration must be nonnegative");
    if(item.contains("display"))validate_display(item["display"], restoring);
    if(item.contains("metadata"))validate_metadata(item["metadata"]);
    for (auto key : {"override", "inlineManifest", "resolvedManifest"}) if(item.contains(key))validate_layer(item[key], restoring);
  }
}
void Playback::refresh_display(Occurrence& occurrence) {
  occurrence.display = resolve_display(state_["settings"], occurrence.defaults, occurrence.item,
                                       occurrence.adjustment);
  ++occurrence.display_revision;
}
void Playback::release_input() {
  if (input_release_ != InputRelease::immediate) {
    input_release_ = InputRelease::pending;
  } else if (input_) {
    input_({{"kind", "releaseAll"}});
  }
}
void Playback::defer_input_release(bool defer) {
  const bool pending = input_release_ == InputRelease::pending;
  input_release_ = defer ? InputRelease::deferred : InputRelease::immediate;
  if (!defer && pending) release_input();
}
void Playback::clear_recovery() {
  recovery_attempt_=0;recovery_at_=0;recovery_error_.clear();recovery_occurrence_.clear();
}
void Playback::finish_offline_capture(bool restore_selection) {
  const auto saved_hold = offline_capture_saved_autoplay_hold_;
  offline_capture_active_ = false;
  offline_capture_overlay_ = nullptr;
  offline_capture_started_at_.reset();
  offline_capture_saved_autoplay_hold_.reset();
  live_observed_ = nullptr;
  if (restore_selection) {
    select(true);
    if (selected_ && saved_hold.has_value()) {
      selected_->autoplay_hold = *saved_hold;
    }
  }
}
void Playback::select(bool recovering,bool skipping_failure) {
  if(!recovering && !skipping_failure){exhausted_items_.clear();unarrived_works_.clear();}
  if(!recovering){clear_recovery();presentation_failure_=nullptr;}
  if (!recovering || !selected_ || selected_->cast_id != cast_id_ || selected_->index != state_["index"])
    offline_slot_started_at_.reset();
  release_input();
  eos_pending_ = false;
  const bool previous_autoplay_hold = selected_ && selected_->autoplay_hold;
  selected_.reset();
  live_observed_ = nullptr;
  media_status_ = nullptr;
  engine_status_ = packaged_engine_;
  ++revision_;
  if (thermal_hold_ || state_["playlist"].is_null() || state_["stopped"] == true || state_["sleeping"] == true) { presented_.reset(); return; }
  // The document outlives every state change below: selected_ shares it.
  const auto document = documents_.of(state_["playlist"]);
  require(static_cast<bool>(document), "storage_corrupt", "The current playlist is not held");
  const auto& playlist = document->json;
  const auto& items = playlist["items"];
  if (items.empty()) { presented_.reset(); return; }
  int index = state_["index"].get<int>();
  require(index >= 0 && index < static_cast<int>(items.size()), "storage_corrupt", "Selection is outside playlist");
  if (!allowed(items[index], state_) || held_slot_blocked(playlist, index, state_)) {
    offline_slot_started_at_.reset();
    if (waiting_for_refresh_activation()) { presented_.reset(); return; }
    auto found = std::find_if(items.begin(), items.end(), [&](const Json& item) { return allowed(item, state_); });
    if (found == items.end()) { presented_.reset(); return; }
    auto next = state_; next["index"] = index = static_cast<int>(found - items.begin()); persist(std::move(next));
  }
  auto defaults=playlist.value("defaults",Json::object());
  const auto& item = items[index];
  selected_ = Occurrence{uuid(), item, resolve_display(state_["settings"], defaults, item), index, generation_, "loading", "", false,
    defaults,state_["context"].get<std::string>(),playlist.value("title",""),playlist.value("curator",""),
    document,state_.value("playlistUrl", ""),cast_id_};
  // Only the device-wide permission holds a work. An authored
  // `display.autoplay: false` is read nowhere on purpose: the FF1 always
  // plays, and no controller can release a per-work hold (ff-player 3.1.0).
  selected_->autoplay_hold = recovering ? previous_autoplay_hold : !global_policy_.at("autoplay").get<bool>();
  selected_at_ = progress_at_ = now_;
  local_wait_started_.reset();
}
bool Playback::showing(int index) const {
  return selected_ && presented_ && presented_->id == selected_->id && selected_->stage == "presented" &&
         selected_->index == index;
}

// Derived policy and card text may change without changing renderer inputs.
bool Playback::same_publisher_item(const Json& a, const Json& b) {
  if (a.size() - a.count("ffWorkV1") != b.size() - b.count("ffWorkV1")) return false;
  for (auto it = a.begin(); it != a.end(); ++it) {
    if (it.key() == "ffWorkV1") continue;
    const auto other = b.find(it.key());
    if (other == b.end() || *other != *it) return false;
  }
  return true;
}

// A cast that lands on the work already on screen (same slot, identical
// item) keeps its renderer: re-sending a playlist must not restart a
// generative work. The occurrence moves to the new cast and generation so
// status, history and later refreshes describe the document now in force;
// its display is resolved again because the new document may style it
// differently.
bool Playback::adopt_presented() {
  if (state_["playlist"].is_null() || state_["stopped"] == true || state_["sleeping"] == true || thermal_hold_) return false;
  const auto document = documents_.of(state_["playlist"]);
  require(static_cast<bool>(document), "storage_corrupt", "The current playlist is not held");
  const auto& playlist = document->json;
  const auto& items = playlist["items"];
  const int index = state_["index"].get<int>();
  if (!showing(index) || index >= static_cast<int>(items.size())) return false;
  const auto& item = items[index];
  // The whole item must match: a renderer is built from more than its source
  // (loop, autoplay, manifest), and only an identical item is surely the same.
  if (!same_publisher_item(item, selected_->item)) return false;
  if (!allowed(item, state_) || held_slot_blocked(playlist, index, state_)) return false;
  // eos_pending_ is kept: a kept renderer that already ended must still advance.
  exhausted_items_.clear(); unarrived_works_.clear(); clear_recovery(); presentation_failure_ = nullptr;
  auto& kept = *selected_;
  kept.item = item; kept.generation = generation_; kept.cast_id = cast_id_;
  kept.defaults = playlist.value("defaults", Json::object());
  kept.context = state_["context"].get<std::string>();
  kept.playlist_title = playlist.value("title", ""); kept.curator = playlist.value("curator", "");
  kept.document = document; kept.playlist_url = state_.value("playlistUrl", "");
  kept.adjustment = Json::object();
  refresh_display(kept);
  presented_ = selected_;
  // Restart the pause clock too, as presented() does: the time paused so
  // far belongs to the old slot and must not be added to the new one.
  offline_slot_started_at_ = pause_at_ = now_;
  ++revision_;
  return true;
}
bool Playback::media_paused(const std::string& occurrence) const {
  // Decode the first frame while paused, then start only once the host has
  // actually exposed it. Setup may cover the incoming work for minutes.
  const bool waiting=!occurrence.empty()&&(!presented_||presented_->id!=occurrence);
  const auto& target = presented_ && occurrence == presented_->id ? presented_ : selected_;
  return state_["paused"] == true || (target && target->autoplay_hold) || waiting;
}
void Playback::replace(Json& next, const Json& p) {
  fields(p, {"playlist", "index", "context", "playlistUrl", "boot", "onlyIfNoPlaylist", "activationTimes"});
  for(auto key:{"boot","onlyIfNoPlaylist"})if(p.contains(key))boolean(p,key);
  require(p.contains("playlist"), "invalid_params", "Missing playlist");
  validate_cast(p["playlist"]);
  optional_text(p,"playlistUrl",16384);
  next["cohortPlan"] = nullptr;
  // One document, shared: a reference when the caller passed one, and
  // interned here when it passed the document itself.
  next["playlist"] = Documents::is_reference(p["playlist"]) ? p["playlist"] : documents_.intern(p["playlist"]);
  next["context"] = p.value("context", "curated");
  require(next["context"] == "curated" || next["context"] == "personal", "invalid_params", "Invalid content context");
  const auto& items = doc(next["playlist"])["items"];
  if(p.contains("index")) require(p["index"].is_number_integer() && p["index"] >= 0 && p["index"] <= max_playlist_items, "invalid_params", "Invalid playlist index");
  int index = p.value("index", 0);
  require(index >= 0 && (items.empty() ? index == 0 : index < static_cast<int>(items.size())), "invalid_params", "Index out of bounds");
  bool any = items.empty();
  for (const auto& item : items) any |= allowed(item, next);
  require(any, "content_blocked", "No item is allowed by the content policy; current playback retained");
  if (!items.empty() && !allowed(items[index], next)) {
    for (size_t i = 0; i < items.size(); ++i) if (allowed(items[i], next)) { index = static_cast<int>(i); break; }
  }
  next["index"] = index;
  next["playlistUrl"] = p.value("playlistUrl", "");
  if(p.value("boot",false)){auto boot=p;boot.erase("boot");boot.erase("onlyIfNoPlaylist");boot["playlist"]=next["playlist"];next["boot"]=boot;}
  next["stopped"] = items.empty(); next["paused"] = false; next["schedule"] = nullptr;
  next["scheduleOutcome"] = nullptr;
  next["pendingUpdate"] = nullptr; next["updateOutcome"] = nullptr;
  // Shuffle is an order of the previous list and does not carry over. Repeat
  // is the device's own setting: a viewer who chose Repeat one keeps it for
  // every work they display until they change it (ff-player 3.1.0).
  next["shuffle"] = false;
  std::vector<int> order(items.size()); std::iota(order.begin(), order.end(), 0);
  next["order"] = order;
}
// Returns 0 for a conditional no-op, 1 for a deferred plan, 2 for a selection.
int Playback::prepare_replace(Json& next,const Json& p){
    replace(next,p);
    // Conditional fallback is checked at the serialized commit boundary, not
    // before controld performs a network fetch that can race a newer cast.
    // A stopped playlist is retained but plays nothing, so the fallback may
    // replace it (ff-player cleared the cast on Disconnect).
    if(p.value("onlyIfNoPlaylist",false)&&!state_["playlist"].is_null()&&!doc(state_["playlist"])["items"].empty()&&state_["stopped"]==false)
      return 0;
    bool reselection = true;
    if(p.contains("activationTimes")){
      // replace() above interned the whole document; the plan and the boot
      // entry below share it.
      const Json whole=next["playlist"];
      const auto& source=doc(whole);
      Json plan={{"playlist",whole},{"context",p.value("context","curated")},{"playlistUrl",p.value("playlistUrl","")},{"activationTimes",p["activationTimes"]},{"started",true}};
      validate_plan(plan,source);Json active;
      auto wall=clock_started_?wall_now_:std::chrono::duration_cast<std::chrono::milliseconds>(std::chrono::system_clock::now().time_since_epoch()).count();
      auto list=cohort(plan,source,wall,active);plan["activeAt"]=active;
      if(list["items"].empty()){
        next=state_;reselection=false;
        // Keep the current artwork until activation, but retire superseded
        // pending owners now. They must not erase this newly accepted plan.
        for(auto key:{"schedule","scheduleOutcome","pendingUpdate","updateOutcome"})next[key]=nullptr;
      }
      else {
        size_t index=0;
        // Preserve an eligible requested occurrence after cohort filtering.
        // A future start item cannot bypass its displayAt boundary.
        if(p.contains("index")) {
          const auto& requested=source["items"][p["index"].get<size_t>()];
          for(size_t i=0;i<list["items"].size();++i)if(list["items"][i]==requested){index=i;break;}
        }
        replace(next,{{"playlist",list},{"index",index},{"context",plan["context"]},{"playlistUrl",plan["playlistUrl"]}});
      }
      next["cohortPlan"]=plan;
      if(p.value("boot",false)) { next["boot"]={{"playlist",whole},{"context",plan["context"]},{"activationTimes",plan["activationTimes"]},{"playlistUrl",plan["playlistUrl"]}}; if(p.contains("index"))next["boot"]["index"]=p["index"]; }
    }
 return reselection?2:1;
}
void strip_playback_plan(Json& playlist) {
  if (!playlist.is_object()) return;
  playlist.erase("ffPlanV1");
  if (playlist.contains("items") && playlist["items"].is_array())
    for (auto& item : playlist["items"]) if (item.is_object()) item.erase("ffWorkV1");
}

static Json legacy_playlist(Json playlist) {
  strip_playback_plan(playlist);
  return playlist;
}

void Playback::import_legacy(const Json& records) {
  // This runs offline, before promotion. Use the same policy and playlist
  // validation as a live cast. Never import a renderer's ready/presented bit.
  for (auto key : {"contentPolicy", "castInfo", "boot_playlist"})
    require(records.contains(key), "invalid_params", "Incomplete legacy storage export");
  if (!records["contentPolicy"].is_null()) command("policy.set", records["contentPolicy"]);
  // The updater returns to the old root when this import throws, and the next
  // nightly OTA would retry the same records forever. A saved setting, boot
  // playlist, cast or schedule that the native validators reject (unknown
  // scaling or label mode, oversized playlist, unsupported source, every work
  // blocked by policy) is therefore dropped, not fatal: the device upgrades
  // and plays what remains, or idles. The content policy above stays fatal on
  // purpose: dropping it would fall back to a more permissive policy.
  //
  // Each setting is imported on its own so one bad value keeps the defaults
  // of that key only, not of every saved preference.
  Json settings = Json::object();
  auto display = records.value("displaySettings", Json(nullptr));
  for (auto key : {"scaling", "framing", "tombstone"})
    if (display.contains(key)) settings[key] = display[key];
  if (records.contains("defaultItemDuration")) settings["durationSeconds"] = records["defaultItemDuration"];
  for (const auto& [key, value] : settings.items()) {
    try {
      command("settings.set", {{key, value}});
    } catch (const std::exception& error) {
      std::cerr << "Legacy setting " << key << " not imported: " << error.what() << '\n';
    }
  }
  const auto& boot = records["boot_playlist"];
  if (!boot.is_null()) {
    try {
      bool wrapped = boot.contains("playlist");
      command("boot.set", {{"playlist", legacy_playlist(wrapped ? boot.at("playlist") : boot)},
                           {"context", wrapped ? boot.value("contentContext", "curated") : "curated"}});
    } catch (const std::exception& error) {
      std::cerr << "Legacy boot playlist not imported: " << error.what() << '\n';
    }
  }
  const auto& cast = records["castInfo"];
  bool cast_imported = false;
  if (cast.is_object() && cast.contains("playlist") && !cast["playlist"].is_null()) {
    try {
      import_legacy_cast(cast);
      cast_imported = true;
    } catch (const std::exception& error) {
      std::cerr << "Legacy cast not imported: " << error.what() << '\n';
    }
  }
  if (!cast_imported && !state_["boot"].is_null()) {
    try {
      // The saved entry holds a reference, which command() refuses.
      dispatch("playback.replace", state_["boot"]);
    } catch (const std::exception& error) {
      std::cerr << "Legacy boot playback not started: " << error.what() << '\n';
    }
  }
  auto schedule = records.value("dp1_scheduled_tasks", Json(nullptr));
  if (!schedule.is_null()) {
    try {
      command("schedule.set", {{"playlist", legacy_playlist(schedule.at("dp1CallData"))}, {"atMs", schedule.at("atMs")},
                               {"context", schedule.value("contentContext", "curated")}});
    } catch (const std::exception& error) {
      std::cerr << "Legacy schedule not imported: " << error.what() << '\n';
    }
  }
}

void Playback::import_legacy_cast(const Json& cast) {
  // ff-player since R7 (3.1.0) keeps playlist.items in document order and
  // stores a shuffled sequence in playOrder, with index counting playOrder
  // slots. Older players (3.0.1) reordered items themselves and have no
  // playOrder. Native state keys index by item and order by item, so map the
  // slot through playOrder. Only a full permutation is trusted: a malformed
  // order would otherwise fail validate_state() on every later start.
  const auto& items = cast["playlist"].value("items", Json::array());
  int index = cast.value("index", 0);
  Json order = nullptr;
  if (cast.contains("playOrder") && cast["playOrder"].is_array() && cast["playOrder"].size() == items.size()) {
    std::vector<bool> seen(items.size(), false);
    bool permutation = true;
    for (const auto& position : cast["playOrder"]) {
      if (!position.is_number_integer() || position.get<int64_t>() < 0 ||
          position.get<int64_t>() >= static_cast<int64_t>(items.size()) || seen[position.get<size_t>()]) {
        permutation = false;
        break;
      }
      seen[position.get<size_t>()] = true;
    }
    if (permutation && index >= 0 && index < static_cast<int>(items.size())) {
      order = cast["playOrder"];
      index = order[index].get<int>();
    }
  }
  command("playback.replace", {{"playlist", legacy_playlist(cast["playlist"])}, {"index", index},
                             {"context", cast.value("contentContext", "curated")},
                             {"playlistUrl", cast.value("playlistUrl", "")}});
  // The cast is selected from here on. A bad loop, shuffle or pause value only
  // loses that intent; it must not discard the cast for the boot playlist.
  try {
    command("playback.mode", {{"loop", cast.value("loopMode", "playlist")}});
    if (cast.value("shuffle", false)) {
      auto next = state_;
      next["shuffle"] = true;
      if (!order.is_null() && order.size() == doc(next["playlist"])["items"].size()) next["order"] = order;
      persist(std::move(next));
    }
    if (cast.value("isPaused", false)) command("playback.pause", {{"paused", true}});
  } catch (const std::exception& error) {
    std::cerr << "Legacy playback mode not fully imported: " << error.what() << '\n';
  }
}

void Playback::system_boot(const std::string& id){
  require(!id.empty()&&id.size()<=64,"invalid_params","Invalid operating-system boot ID");
  if(state_.value("systemBootId","")==id)return;
  auto next=state_;int action=0;
  // First native activation imports current intent; only a later OS boot
  // executes the saved boot playlist. A host restart keeps the same boot ID.
  if(state_.contains("systemBootId")&&!state_["boot"].is_null()){
    auto params=state_["boot"];params.erase("clear");params.erase("id");params.erase("atMs");
    // Older refreshes could leave the saved index beyond the new playlist.
    const bool stale_index = params.contains("index") && params["index"] > 0 &&
                             params["index"] >= doc(params["playlist"])["items"].size();
    if (stale_index) params["index"] = 0;
    try{action=prepare_replace(next,params);}
    catch(const Error& error){
      if(error.code!="content_blocked")throw;
      next=state_;next["scheduleOutcome"]={{"id",uuid()},{"atMs",0},{"executedAtMs",wall_ms()},{"instance",instance_},{"generation",generation_},{"outcome","failed"},{"error",{{"code",error.code},{"message",error.what()}}}};
    }
    if (stale_index) next["boot"]["index"] = 0;
  }
  // The retained frame still owns refreshes when boot restores the same deferred source.
  bool same_hold = false;
  if (action == 1 && waiting_for_refresh_activation()) {
    auto& restored = next["cohortPlan"];
    restored["started"] = false;
    same_hold = restored == state_["cohortPlan"];
    restored["started"] = !same_hold;
  }
  next["systemBootId"]=id;persist(std::move(next));
  if(action){++generation_;if(!same_hold)cast_id_=uuid();if(action==2)select();}
}

Json Playback::command(std::string_view method, const Json& p, bool admitted) {
  require(p.is_object(), "invalid_params", "params must be an object");
  // A reference names a document this runtime already holds. Only internal
  // callers (a saved boot or schedule entry, through dispatch()) and the
  // protocol layer after admit() may pass one. To any other caller it is what
  // it always was: an object without items.
  require(admitted || !p.contains("playlist") || !Documents::is_reference(p["playlist"]), "playlist_invalid", "Playlist must contain items");
  // Superseded documents go once the operation is over, whether it succeeded
  // or threw: a caller that asks for one afterwards must not be served it.
  struct Sweep { Playback& self; ~Sweep() { self.admitted_valid_.clear(); self.sweep_documents(); } } sweep{*this};
  return dispatch(method, p);
}
Json Playback::dispatch(std::string_view method, const Json& p) {
  // On the socket Protocol answers these itself, in the connection's form
  // (protocol version 1 or 2). This path serves in-process callers only.
  if (method == "state.get" || method == "health.get") { fields(p, {}); return snapshot(); }
  if (method == "history.list") { fields(p, {}); return {{"records", state_["history"]}, {"incomplete", state_["historyIncomplete"]}, {"activeOccurrence", presented_ ? Json(presented_->id) : Json(nullptr)}}; }
  if (method == "history.resolve") {
    fields(p, {"recordId"}); auto id = string_field(p, "recordId", 64);
    for (const auto& record : state_["history"]) if (record["recordId"] == id) return record;
    throw Error("not_found", "History record is no longer retained");
  }
  if(method=="health.set"){
    fields(p,{"thermal","serviceFailure"});require(!p.empty(),"invalid_params","Missing health signal");
    bool thermal=p.contains("thermal")?boolean(p,"thermal"):thermal_hold_;
    bool service=p.contains("serviceFailure")?boolean(p,"serviceFailure"):service_failure_;
    if (thermal != thermal_hold_ || service != service_failure_) {
      const bool thermal_changed = thermal != thermal_hold_;
      thermal_hold_ = thermal;
      service_failure_ = service;
      if (thermal_changed) {
        if (thermal_hold_ && offline_capture_active_) {
          finish_offline_capture(false);
        }
        select();
      }
      ++revision_;
    }
    return {{"outcome","applied"},{"generation",generation_},{"revision",revision_}};
  }
  if (method == "artworkPermissions.get") { fields(p, {}); return global_policy_; }
  if (method == "policy.get") { fields(p, {}); return state_["policy"]; }
  if (method == "artworkPermissions.set") {
    validate_global_policy(p);
    auto next = global_policy_;
    next.update(p, true);
    auto grants = next;
    grants["cache"] = global_policy_.at("cache");
    bool changed = grants != global_policy_;
    bool cache_changed = next.at("cache") != global_policy_.at("cache");
    const bool durable = store_.save_global_policy(next);
    global_policy_ = std::move(next);
    if (changed) {
      if (offline_capture_active_) finish_offline_capture(false);
      presented_.reset();
      select();
    }
    if (cache_changed && !changed) ++revision_;
    // Once rename succeeds, even a directory-sync error must retire old grants.
    require(durable, "storage_unavailable", "Global policy applied but directory sync failed; retry the update");
    return {{"outcome", changed && selected_ ? "accepted" : "applied"}, {"generation", generation_},
            {"revision", revision_}, {"occurrence", selected_ ? Json(selected_->id) : Json(nullptr)}};
  }
  if (method == "playback.update") {
    if(!p.contains("activationTimes"))return update_playlist(p);
    fields(p,{"items","context","ffPlanV1","retireBlockedCurrent","activationTimes"});
    // A live source may publish its first displayAt after the initial cast.
    // Stopping playback revokes that ownership even though the playlist remains on disk.
    const bool timed = state_.contains("cohortPlan") && !state_["cohortPlan"].is_null();
    require(timed || (!state_["playlist"].is_null() && state_["stopped"] == false),
            "stale_generation", "Timed source no longer owns playback");
    const auto& previous = timed ? state_["cohortPlan"] : state_;
    Json plan = {{"playlist", nullptr}, {"context", previous["context"]},
                 {"playlistUrl", previous["playlistUrl"]}, {"started", true}};
    require(p.contains("items"),"invalid_params","Missing items");
    // The refreshed document: the previous one with the new items. Built
    // member by member, so the old item list is never copied.
    const auto& before = doc(previous["playlist"]);
    const bool items_changed = before["items"] != p["items"] ||
        before.value("ffPlanV1",Json(nullptr)) != p.value("ffPlanV1",Json(nullptr));
    Json refreshed = Json::object();
    for (auto it = before.begin(); it != before.end(); ++it)
      if (it.key() != "items" && !(items_changed && (it.key() == "signature" || it.key() == "signatures")))
        refreshed[it.key()] = it.value();
    if (p.contains("retireBlockedCurrent")) boolean(p,"retireBlockedCurrent");
    require(previous["context"]!="curated" || p.value("context","curated")!="personal",
            "invalid_params","Refresh cannot reclassify curated playback as personal");
    refreshed.erase("ffPlanV1");
    if (p.contains("ffPlanV1")) refreshed["ffPlanV1"]=p["ffPlanV1"];
    refreshed["items"]=p["items"];plan["activationTimes"]=p["activationTimes"];
    plan["context"]=p.value("context",plan["context"].get<std::string>());
    plan["playlist"]=Json::object();validate_plan(plan,refreshed);validate_playlist(refreshed);
    // Interned once it is valid; the plan, and anything compared with it,
    // holds the reference.
    plan["playlist"]=documents_.intern(std::move(refreshed));
    const auto& planned=doc(plan["playlist"]);
    Json active;auto list=cohort(plan,planned,clock_started_?wall_now_:wall_ms(),active);plan["activeAt"]=active;
    if(list["items"].empty()){
      plan["started"] = false;
      auto next=state_;
      const auto& items = planned["items"];
      auto policy = state_;
      policy["context"] = plan["context"];
      const bool retain_frame = presented_ && presented_->cast_id == cast_id_;
      const bool restore_frame = retain_frame && (!selected_ || selected_->id != presented_->id);
      const bool retire=!retain_frame || p.value("retireBlockedCurrent",false) || items.empty() ||
                        refresh_blocks(*presented_,items,policy);
      const auto update_id=uuid();
      next["updateOutcome"]={{"id",update_id},{"outcome","applied"},{"contentBlocked",false}};
      refresh_boot(next, previous["playlist"], plan["playlist"], plan["context"], plan);
      next["pendingUpdate"]=nullptr;
      if (retire) {
        next["playlist"]=list;
        next["context"]=plan["context"];
        next["playlistUrl"]=plan["playlistUrl"];
        update_order(next,0);
        next["stopped"]=true;
      } else if (restore_frame) {
        // A refresh can arrive after the next slot starts loading but before it
        // reaches the screen. Only the frame already on screen may finish.
        next["playlist"] = documents_.intern(presented_->document);
        next["context"] = presented_->context;
        next["playlistUrl"] = presented_->playlist_url;
        update_order(next, presented_->index);
      }
      next["cohortPlan"]=plan;
      persist(std::move(next));++generation_;
      if (retire) select();
      else if (restore_frame) {
        clear_recovery();
        eos_pending_ = false;
        presentation_failure_ = media_status_ = nullptr;
        engine_status_ = packaged_engine_;
        selected_ = presented_;
      }
      return {{"outcome","applied"},{"generation",generation_},{"revision",revision_},{"updateId",update_id}};
    }
    auto params=p;params.erase("activationTimes");params["items"]=list["items"];
    return update_playlist(params,plan);
  }
  if (method == "connectivity.set") {
    fields(p,{"online", "sources"});
    const bool online = boolean(p, "online");
    bool sources_changed = false;
    if (p.contains("sources")) {
      const auto& sources = p.at("sources");
      fields(sources, {"bundleRoot", "gatewayHosts", "gateway", "userAgent"});
      require(string_field(sources, "bundleRoot", 4096).starts_with("/"), "invalid_params", "Expected an absolute bundle directory");
      optional_text(sources, "gateway", 4096);
      optional_text(sources, "userAgent", 1024);
      if (sources.contains("gatewayHosts")) {
        require(sources["gatewayHosts"].is_array() && sources["gatewayHosts"].size() <= 1024, "invalid_params", "Invalid gateway host list");
        for (const auto& host : sources["gatewayHosts"]) require(host.is_string() && host.get_ref<const std::string&>().size() <= 253, "invalid_params", "Invalid gateway host");
      }
      sources_changed = connectivity_known_ && !connectivity_assumed_ && sources != artwork_sources_;
      artwork_sources_ = sources;
    }
    // A work that failed while online was only assumed had no gateway
    // routing; retry it now that the real report has supplied the sources.
    const bool was_assumed=connectivity_assumed_;
    bool was_online=online_;online_=online;connectivity_known_=true;connectivity_assumed_=false;
    if (online_) {
      passive_softap_started_at_.reset();
      passive_softap_cleared_ = false;
    }
    const bool went_offline = was_online && !online_;
    if (went_offline && selected_ && presented_ && selected_->id == presented_->id &&
        !offline_slot_started_at_)
      offline_slot_started_at_ = presented_at_;
    // An offline edge replaces the browser network namespace. Keep the old
    // presentation until the isolated replacement has a frame. An online edge
    // only retries failed/incomplete replay; healthy works keep their state.
    bool incomplete_offline=!media_status_.is_null()&&media_status_.value("offline",false)&&(media_status_.value("cacheMisses",uint64_t{0})>0||media_status_.value("unsupportedWorkerTargets",uint64_t{0})>0);
    if (offline_capture_active_ && went_offline) {
      clear_recovery();
      finish_offline_capture(true);
    } else if(selected_&&(sources_changed||went_offline||((!was_online||was_assumed)&&online_&&(selected_->stage=="failed"||incomplete_offline)))){clear_recovery();select(true);}
    ++revision_;return {{"outcome","applied"}};
  }
  if (method == "display.rejected") {
    fields(p, {});
    rejection_until_ = now_ + 8000;
    rejection_generation_ = generation_;
    ++revision_;
    return {{"outcome", "applied"}};
  }
  if (method == "overlay.set") {
    validate_overlay(p);
    auto owner=p["owner"].get<std::string>(),state=p["state"].get<std::string>();
    // Legacy ready is a non-visible setup state, not a success title panel.
    if(state=="hidden" || (owner=="setup" && state=="ready")) {
      if(!overlay_.is_null() && overlay_["owner"]==owner)overlay_=nullptr;
    } else {
      if (owner == "setup" && state == "softap_qr") {
        const bool passive = p.contains("fields") && p["fields"].value("passive", false);
        if (passive) {
          // Anchor the 1-minute display window on the first passive join QR of
          // this offline episode; subsequent SoftAP recheck blinks inherit it.
          if (!passive_softap_started_at_) passive_softap_started_at_ = now_;
        } else {
          // Explicit setup (user-requested, attached phone, retry after failure)
          // owns the screen immediately and starts fresh for any later episode.
          passive_softap_started_at_.reset();
          passive_softap_cleared_ = false;
        }
      }
      overlay_=p;
      if (!overlay().is_null()) release_input();
    }
    ++revision_; return {{"outcome", "applied"}};
  }
  if (method == "offlineCapture.set") {
    fields(p, {"stop", "item", "current", "total", "afterOccurrence"});
    if (p.value("stop", false)) {
      require(!p.contains("item") && !p.contains("current") && !p.contains("total") && !p.contains("afterOccurrence"),
              "invalid_params", "offlineCapture.set stop takes no item fields");
      if (offline_capture_active_) {
        finish_offline_capture(true);
      }
      return {{"outcome", "applied"}, {"generation", generation_}, {"revision", revision_}};
    }
    require(!thermal_hold_, "thermal_hold", "Cannot run offline capture during thermal hold");
    require(online_ || !connectivity_known_, "offline", "Cannot capture software artwork while offline");
    if (p.contains("afterOccurrence")) {
      const auto prev = string_field(p, "afterOccurrence", 64);
      require(offline_capture_active_ && selected_ && selected_->id == prev,
              "capture_preempted", "Offline capture batch was preempted");
    }
    require(p.contains("item") && p["item"].is_object(), "invalid_params", "offlineCapture.set requires item");
    require(p.contains("current") && p["current"].is_number_integer() && p["current"].get<int64_t>() >= 1 &&
                p["current"].get<int64_t>() <= static_cast<int64_t>(max_playlist_items),
            "invalid_params", "Invalid offlineCapture current");
    require(p.contains("total") && p["total"].is_number_integer() &&
                p["total"].get<int64_t>() >= p["current"].get<int64_t>() &&
                p["total"].get<int64_t>() <= static_cast<int64_t>(max_playlist_items),
            "invalid_params", "Invalid offlineCapture total");
    auto item = p["item"];
    item.erase("ffWorkV1");
    const auto src = item.value("source", "");
    require(src.starts_with("http://") || src.starts_with("https://"),
            "invalid_params", "offlineCapture.set requires an HTTP(S) item source");
    Json synthetic = {
        {"dpVersion", "1.0.0"},
        {"id", "offline-capture"},
        {"slug", "offline-capture"},
        {"title", "Offline capture"},
        {"items", Json::array({item})},
    };
    auto document = build_document(std::move(synthetic));
    validate_playlist_document(document->json, false, document->text.size());
    if (!offline_capture_active_) {
      offline_capture_saved_autoplay_hold_ =
          selected_ ? std::optional<bool>(selected_->autoplay_hold) : std::nullopt;
    }
    release_input();
    clear_recovery();
    eos_pending_ = false;
    presentation_failure_ = nullptr;
    presented_.reset();
    live_observed_ = nullptr;
    media_status_ = nullptr;
    engine_status_ = packaged_engine_;
    offline_capture_active_ = true;
    offline_capture_started_at_ = now_;
    offline_capture_overlay_ = {
        {"owner", "offline_cache"},
        {"state", "downloading"},
        {"fields", {{"current", p["current"]}, {"total", p["total"]}}},
    };
    const auto& validated_item = document->json["items"][0];
    selected_ = Occurrence{uuid(), validated_item, resolve_display(state_["settings"], Json::object(), validated_item),
                           0, generation_, "loading", "", false, Json::object(), "personal", "", "", document, "", ""};
    selected_at_ = progress_at_ = now_;
    ++revision_;
    return {{"outcome", "accepted"}, {"occurrence", selected_->id}, {"generation", generation_}, {"revision", revision_}};
  }
  if (method == "input.dispatch") {
    require(p.contains("occurrence") && presented_ && p["occurrence"] == presented_->id, "stale_occurrence", "Input target is not currently presented");
    require(overlay().is_null() && state_["sleeping"] == false && (!selected_ || selected_->stage!="failed") && !composition_pending(), "input_blocked", "Device UI or a pending presentation change owns focus");
    require(static_cast<bool>(input_), "unavailable", "No presentation backend");
    auto kind=string_field(p,"kind",32);
    if(kind=="move"){
      fields(p,{"kind","occurrence","x","y","dx","dy","referenceWidth"});
      if(p.contains("referenceWidth"))require(p["referenceWidth"].is_number()&&p["referenceWidth"]>=1&&p["referenceWidth"]<=16384&&!p.contains("x")&&!p.contains("y"),"invalid_params","Reference width requires relative coordinates and must be 1..16384");
      for(auto key:{"x","y","dx","dy"})if(p.contains(key))require(p[key].is_number()&&std::abs(p[key].get<double>())<=16384,"invalid_params","Input coordinate exceeds bounds");
    }else if(kind=="button"){
      fields(p,{"kind","occurrence","button","down","clicks"});boolean(p,"down");
      for(auto key:{"button","clicks"})if(p.contains(key))require(p[key].is_number_integer()&&p[key]>=1&&p[key]<=3,"invalid_params","Invalid mouse button/click count");
    }else if(kind=="wheel"){
      fields(p,{"kind","occurrence","dx","dy"});
      for(auto key:{"dx","dy"})if(p.contains(key))require(p[key].is_number_integer()&&p[key]>=-32768&&p[key]<=32768,"invalid_params","Invalid scroll amount");
    }else if(kind=="key"){
      fields(p,{"kind","occurrence","usage","down"});boolean(p,"down");
      require(p.contains("usage")&&p["usage"].is_number_integer()&&p["usage"]>=1&&p["usage"]<=255,"invalid_params","Invalid USB HID keyboard usage");
      physical_key(p["usage"].get<int>());
    }else if(kind=="text"){fields(p,{"kind","occurrence","text"});string_field(p,"text",4096);}
    else if(kind=="releaseAll")fields(p,{"kind","occurrence"});
    else throw Error("invalid_params","Unknown input kind");
    input_(p); return {{"outcome", "accepted"}};
  }
  if (method == "media.seek") {
    fields(p,{"occurrence","seconds"});
    require(presented_ && p.value("occurrence","") == presented_->id,"stale_occurrence","Seek target is not currently presented");
    require(p.contains("seconds") && p["seconds"].is_number(),"invalid_params","Expected seconds");
    auto seconds=p["seconds"].get<double>();require(std::isfinite(seconds)&&seconds>=0&&seconds<=86400000,"invalid_params","Invalid seek position");
    require(bool(seek_),"unavailable","No media backend");seek_(presented_->id,seconds);
    return {{"outcome","accepted"},{"occurrence",presented_->id}};
  }
  if(method=="presentation.set"){
    fields(p,{"occurrence","display"});
    auto id=string_field(p,"occurrence",64);
    require(selected_&&presented_&&selected_->id==id&&presented_->id==id&&selected_->stage=="presented","stale_occurrence","Presentation target changed or is still loading");
    require(!transition_stage_ || composition_.value("occurrence", "") != id,
            "stale_occurrence", "Presentation is still transitioning");
    require(p.contains("display"),"invalid_params","Missing presentation settings");
    auto adjustment=p["display"];fields(adjustment,{"scaling","margin","background"});validate_display(adjustment);
    for(const auto& field:adjustment.items())require(allows_display_override(selected_->display,field.key()),"presentation_locked","Artwork locks "+field.key());
    auto colors=adjustment;colors.erase("margin");validate_settings(colors);
    selected_->adjustment.update(adjustment);
    refresh_display(*selected_);
    presented_->adjustment=selected_->adjustment;presented_->display=selected_->display;presented_->display_revision=selected_->display_revision;
    ++revision_;
    return {{"outcome","accepted"},{"generation",generation_},{"revision",revision_},{"occurrence",id},{"acceptedCompositionRevision",composition_revision_}};
  }
  auto next = state_;
  bool reselection = false, generation = false;
  const bool preempts_offline_capture =
      method == "playback.replace" || method == "playback.select" || method == "playback.refresh" ||
      method == "playback.stop" || method == "playback.cancel" || method == "playback.sleep" ||
      method == "playback.pause" || method == "playback.mode";
  const bool was_offline_capture = offline_capture_active_ && preempts_offline_capture;
  const auto saved_offline_capture_hold =
      was_offline_capture ? offline_capture_saved_autoplay_hold_ : std::nullopt;
  if (method == "playback.replace") {
    const auto action=prepare_replace(next,p);
    if(!action){
      if (was_offline_capture) {
        finish_offline_capture(true);
      }
      return {{"outcome","applied"},{"generation",generation_},{"revision",revision_},{"occurrence",selected_?Json(selected_->id):Json(nullptr)}};
    }
    generation=true;reselection=was_offline_capture||action==2;
  }
  else if (method == "playback.select") {
    fields(p, {"index"}); require(!next["playlist"].is_null() && p.contains("index") && p["index"].is_number_integer(), "invalid_params", "Missing playlist or index");
    require(p["index"] >= 0 && p["index"] <= max_playlist_items, "invalid_params", "Invalid playlist index");
    int index = p["index"].get<int>();
    require(index >= 0 && index < static_cast<int>(doc(next["playlist"])["items"].size()), "invalid_params", "Index out of bounds");
    if (waiting_for_refresh_activation() && index != next["index"]) {
      require(apply_pending_update(index), "invalid_params", "Selected work is outside the eligible cohort");
      if (was_offline_capture) finish_offline_capture(false);
      return {{"outcome",selected_ ? "accepted" : "applied"},{"generation",generation_},{"revision",revision_},
              {"occurrence",selected_ ? Json(selected_->id) : Json(nullptr)}};
    }
    require(allowed(doc(next["playlist"])["items"][index], next) && !held_slot_blocked(doc(next["playlist"]), index, next),
            "content_blocked", "Selected work is blocked");
    // Jumping to the work already on screen starts its slot again and leaves
    // the renderer alone, as the 3.1.0 timeline did.
    const bool on_screen = !was_offline_capture && state_["stopped"] == false && showing(index) && selected_->cast_id == cast_id_;
    next["index"] = index; next["stopped"] = false; reselection = was_offline_capture || !on_screen;
    if (on_screen) offline_slot_started_at_ = pause_at_ = now_;
  } else if (method == "playback.refresh") { fields(p, {}); require(selected_.has_value(), "no_artwork", "No active artwork to refresh"); reselection = true; }
  else if (method == "playback.stop" || method == "playback.cancel") { fields(p, {}); next["stopped"] = true; next["cohortPlan"]=nullptr; next["schedule"]=nullptr; next["pendingUpdate"]=nullptr; next["updateOutcome"]=nullptr; reselection = generation = true; }
  else if (method == "playback.sleep") { fields(p, {"sleeping"}); next["sleeping"] = boolean(p, "sleeping"); reselection = was_offline_capture || next["sleeping"] != state_["sleeping"]; }
  else if (method == "playback.pause") { fields(p, {"paused"}); next["paused"] = boolean(p, "paused"); reselection = was_offline_capture; }
  else if (method == "playback.mode") {
    fields(p, {"loop", "shuffle"});
    if (p.contains("loop")) { require(p["loop"] == "none" || p["loop"] == "playlist" || p["loop"] == "one", "invalid_params", "Invalid loop mode"); next["loop"] = p["loop"]; }
    if (p.contains("shuffle")) {
      next["shuffle"] = boolean(p, "shuffle");
      require(!next["playlist"].is_null() && !doc(next["playlist"])["items"].empty(), "invalid_params", "No playlist to shuffle");
      std::vector<int> order(doc(next["playlist"])["items"].size());
      std::iota(order.begin(),order.end(),0);
      if (next["shuffle"] == true) {
        // Anchor the current slot, not its URL: adjacent equal-URL works are
        // distinct occurrences and every remaining slot must still be visited.
        auto current=std::find(order.begin(),order.end(),next["index"].get<int>());
        std::iter_swap(order.begin(),current);
        std::mt19937 random(std::random_device{}());
        std::shuffle(order.begin()+1,order.end(),random);
      }
      next["order"]=order;
    }
    reselection = was_offline_capture;
  } else if (method == "settings.set") { validate_settings(p); next["settings"].update(p); }
  else if (method == "policy.set") {
    fields(p, {"version", "showMatureContent", "strictPersonal", "blockUnratedCurated"});
    require(p.contains("version")&&p["version"].is_number_integer()&&p["version"] == 1, "invalid_params", "Unsupported content policy version");
    next["policy"] = {{"version", 1}, {"showMatureContent", boolean(p, "showMatureContent")}, {"strictPersonal", boolean(p, "strictPersonal")}, {"blockUnratedCurated", boolean(p, "blockUnratedCurated")}};
    reselection = !selected_ || !allowed(selected_->item, next) ||
                  (selected_->cast_id == cast_id_ && held_slot_blocked(selected_->playlist(), selected_->index, next));
  } else if (method == "schedule.set" || method == "boot.set") {
    fields(p, {"playlist", "context", "atMs", "clear", "index", "playlistUrl", "activationTimes"});
    auto key = method == "boot.set" ? "boot" : "schedule";
    if (p.value("clear", false)) next[key] = nullptr;
    else {
      require(p.contains("playlist"), "invalid_params", "Missing playlist"); validate_cast(p["playlist"]);
      require(p.value("context","curated")=="curated"||p.value("context","curated")=="personal","invalid_params","Invalid content context");
      if (method == "schedule.set") require(p.contains("atMs") && p["atMs"].is_number_integer() && p["atMs"].get<int64_t>() > 0, "invalid_params", "Invalid schedule timestamp");
      optional_text(p,"playlistUrl",16384);
      if(p.contains("index"))require(p["index"].is_number_integer()&&p["index"]>=0&&(doc(p["playlist"])["items"].empty()?p["index"]==0:p["index"]<doc(p["playlist"])["items"].size()),"invalid_params","Invalid scheduled index");
      if(p.contains("activationTimes")){Json plan=Json::object();for(auto it=p.begin();it!=p.end();++it)if(it.key()!="atMs"&&it.key()!="clear"&&it.key()!="index"&&it.key()!="playlist")plan[it.key()]=it.value();plan["playlist"]=Json::object();validate_plan(plan,doc(p["playlist"]));}
      next[key] = p;
      if(method=="schedule.set")next[key]["id"]=uuid();
    }
    if(method=="schedule.set")next["scheduleOutcome"]=nullptr;
  } else throw Error("unknown_method", "Method is not supported by this runtime");
  const bool was_paused = state_["paused"].get<bool>();
  if (was_offline_capture) finish_offline_capture(false);
  persist(std::move(next));
  if(method=="policy.set"&&presented_){
    // The outgoing occurrence can belong to a different playlist/context
    // while a new cast loads. Policy retirement must inspect that occurrence,
    // not borrow the incoming cast's potentially more permissive context.
    auto presented_policy=state_;presented_policy["context"]=presented_->context;
    if(!allowed(presented_->item,presented_policy) ||
       (presented_->cast_id == cast_id_ && held_slot_blocked(presented_->playlist(), presented_->index, state_))){release_input();presented_.reset();}
  }
  if (method == "settings.set") {
    if (selected_) refresh_display(*selected_);
    if (presented_) refresh_display(*presented_);
  }
  if (generation) { ++generation_; cast_id_=uuid(); }
  if (reselection && method == "playback.replace" && adopt_presented()) reselection = false;
  if (reselection) select();
  if (method == "playback.pause") {
    if (selected_) selected_->autoplay_hold = false;
    if (presented_) presented_->autoplay_hold = false;
  } else if (was_offline_capture && selected_ && saved_offline_capture_hold.has_value() &&
             (method == "playback.sleep" || method == "playback.mode")) {
    selected_->autoplay_hold = *saved_offline_capture_hold;
  }
  if (state_["paused"] == true && !was_paused) pause_at_ = now_;
  if (state_["paused"] == false && was_paused) {
    const auto paused_time = now_ - pause_at_;
    presented_at_ += paused_time;
    if (offline_slot_started_at_) *offline_slot_started_at_ += paused_time;
  }
  return {{"outcome", reselection && selected_ ? "accepted" : "applied"}, {"generation", generation_}, {"revision", revision_}, {"occurrence", selected_ ? Json(selected_->id) : Json(nullptr)}};
}
bool Playback::offline_playback_degraded() const {
  if (!connectivity_known_ || online_) return false;
  if (display_rejected()) return true;
  if (!selected_ || selected_->stage == "presented") return false;
  const auto& source = selected_->item.at("source").get_ref<const std::string&>();
  // These works have no live source to reconnect to. Keep their own error.
  if (source.starts_with("data:") || !local_artwork_name(source).empty() ||
      selected_->item.contains("ffCapsuleId"))
    return false;
  return selected_->stage == "failed" || !recovery_error_.empty() || !presentation_failure_.is_null();
}
bool Playback::setup_active() const {
  if (!overlay_.is_object() || overlay_.value("owner", "") != "setup") return false;
  // A saved work that is loading gets the loading cover, not the artwork.
  const auto active = overlay();
  return (active.is_object() && active.value("owner", "") == "setup") || !selected_;
}
Json Playback::overlay() const {
  // A reconnect advisory can yield before presentation. Waiting for presented()
  // here would deadlock because the overlay itself blocks presentation.
  // Setup narration that paints nothing (scanning, connecting, finalizing,
  // join_failed, setup_error) must not hold the wall either: with no panel
  // to explain it, a held work would look frozen. The request stays stored
  // so a later hide by its owner still matches.
  if (overlay_.is_object() && overlay_panel(overlay_).empty()) {
    return offline_capture_active_ ? offline_capture_overlay_ : Json(nullptr);
  }
  // feral-file#3635: on an offline unit with a ready saved work, the automatic
  // Wi-Fi join QR shows for one minute after the episode's first raise, then
  // clears and stays cleared across SoftAP recheck blinks.
  if (overlay_.is_object() && overlay_.value("owner", "") == "setup" &&
      overlay_.contains("fields") && overlay_["fields"].value("passive",false) && connectivity_known_ && !online_ &&
      passive_softap_cleared_ &&
      (presented_ || (selected_ && selected_->frame_available && selected_->stage != "failed"))) {
    return offline_capture_active_ ? offline_capture_overlay_ : Json(nullptr);
  }
  if (!overlay_.is_null()) return overlay_;
  if (offline_capture_active_) return offline_capture_overlay_;
  return nullptr;
}

size_t Playback::inline_document_bytes() const {
  const auto bytes_of = [&](const Json& slot) { const auto held = documents_.of(slot); return held ? held->text.size() : size_t(0); };
  size_t total = bytes_of(state_["playlist"]);
  if (presented_ && presented_->document) total += presented_->document->text.size();
  const auto& stored_schedule = state_["schedule"];
  if (stored_schedule.is_object() && stored_schedule.contains("playlist")) total += bytes_of(stored_schedule["playlist"]);
  if (!selected_ && !presented_ && state_.contains("cohortPlan") && state_["cohortPlan"].is_object())
    total += bytes_of(state_["cohortPlan"]["playlist"]);
  return total;
}
Json Playback::snapshot(bool references) const {
  Json waiting_source = nullptr;
  if (!selected_ && !presented_ && state_.contains("cohortPlan") && !state_["cohortPlan"].is_null()) {
    const auto& plan = state_["cohortPlan"];
    waiting_source = {{"playlistUrl",plan["playlistUrl"]},{"context",plan["context"]}};
    if (references) waiting_source["playlistRef"] = playlist_reference(documents_.of(plan["playlist"]));
    else waiting_source["playlist"] = doc(plan["playlist"]);
  }
  // The documents are added last, in one form or the other, so the reference
  // form never copies a document only to discard it.
  const auto& stored_schedule = state_["schedule"];
  Json schedule = nullptr;
  if (stored_schedule.is_object() && stored_schedule.contains("playlist")) {
    schedule = Json::object();
    for (auto it = stored_schedule.begin(); it != stored_schedule.end(); ++it)
      if (it.key() != "playlist") schedule[it.key()] = it.value();
    if (references) schedule["playlistRef"] = playlist_reference(documents_.of(stored_schedule["playlist"]));
    else schedule["playlist"] = doc(stored_schedule["playlist"]);
  } else {
    schedule = stored_schedule;
  }
  Json snapshot = {{"waitingSource",std::move(waiting_source)},{"instance", instance_}, {"generation", generation_}, {"revision", revision_}, {"protection",{{"thermal",thermal_hold_},{"serviceFailure",service_failure_}}},
          {"host", "responsive"}, {"engine",engine_status_}, {"notice",runtime_notice()}, {"renderer", selected_ ? selected_->stage : "absent"},
          {"storage", {{"health",storage_error_.empty()?"available":"write_failed"},{"error",storage_error_}}},
          {"presentationFailure",presentation_failure_},
          {"composition",presented_&&!composition_.is_null()&&composition_.value("occurrence","")==presented_->id?composition_:Json(nullptr)},
          {"recovery",{{"attempt",recovery_attempt_},{"limit",3},{"pending",recovery_at_!=0},
            {"exhausted",selected_&&selected_->stage=="failed"&&recovery_attempt_==3},
            {"lastError",recovery_error_},{"failedOccurrence",recovery_occurrence_},
            {"retryDelayMs",recovery_at_?1000<<recovery_attempt_:0}}},
          {"selected", occurrence_json(selected_)}, {"presented", occurrence_json(presented_)},
          {"presentedOwnsCast", presented_ && presented_->cast_id == cast_id_},
          {"presentedPlaylistUrl", presented_ ? presented_->playlist_url : ""},
          {"stopped", state_["stopped"]}, {"sleeping", state_["sleeping"]}, {"paused", state_["paused"]},
          {"playlistUrl", state_.value("playlistUrl", "")},
          {"artworkPermissions", global_policy_},
          {"loop", state_["loop"]}, {"shuffle", state_["shuffle"]}, {"settings", state_["settings"]},
          // Document indices of the current playlist in play order. Controllers
          // list and step the queue in this order; it differs from document
          // order only while shuffled.
          {"order", state_.value("order", Json::array())},
          {"context", state_["context"]}, {"overlay", overlay()}, {"online", online_}, {"connectivityKnown",connectivity_known_}, {"media",media_status_}, {"mediaPaused",media_paused()}, {"liveObserved", live_observed_},
          {"schedule",std::move(schedule)},{"scheduleOutcome",state_.value("scheduleOutcome",Json(nullptr))},
          {"pendingUpdate",state_.value("pendingUpdate",Json(nullptr)).is_null()?Json(nullptr):Json{
            {"id",state_["pendingUpdate"]["id"]},{"itemCount",doc(state_["pendingUpdate"]["playlist"])["items"].size()}}},
          {"updateOutcome",state_.value("updateOutcome",Json(nullptr))}};
  if (references) {
    snapshot["playlistRef"] = playlist_reference(documents_.of(state_["playlist"]));
    snapshot["presentedPlaylistRef"] = presented_ ? playlist_reference(presented_->document) : Json(nullptr);
  } else {
    snapshot["playlist"] = doc(state_["playlist"]);
    snapshot["presentedPlaylist"] = presented_ ? presented_->playlist() : Json(nullptr);
  }
  return snapshot;
}
void Playback::runtime_notice(const std::string& id,const std::string& message){
 if(!selected_||selected_->id!=id)return;
 Json notice={{"occurrence",id},{"category","offline_dependencies"},{"message",message.substr(0,1024)}};
 if(notice!=runtime_notice_){runtime_notice_=std::move(notice);++revision_;}
}
void Playback::media_status(const std::string& id,const Json& status) {
  if(!selected_||selected_->id!=id||now_-media_status_at_<1000)return;
  media_status_=status;media_status_["occurrence"]=id;media_status_["sampledAtMs"]=wall_ms();
  ++revision_;media_status_at_=now_;
}
void Playback::live_observed(const std::string& id, const std::string& source, Json resources,
                             bool incomplete, const std::string& entry) {
  if (!selected_ || selected_->id != id) return;
  // Hard aggregate cap far below the 4 MiB watchdog hello frame limit so a
  // header-heavy artwork can never break player health probes (feral-file#3635).
  static constexpr size_t kMaxLiveObservedBytes = 256 * 1024;
  Json payload = {{"occurrence", id}, {"source", source}, {"resources", std::move(resources)}};
  if (!entry.empty()) payload["entry"] = entry;
  if (incomplete || payload.dump().size() > kMaxLiveObservedBytes) {
    payload["resources"] = Json::array();
    payload["incomplete"] = true;
  }
  if (payload == live_observed_) return;
  live_observed_ = std::move(payload);
  ++revision_;
}
void Playback::progress(const std::string& id) {
  if (selected_ && selected_->id == id) progress_at_ = now_;
}
void Playback::awaiting_local(const std::string& id) {
  if (!selected_ || selected_->id != id || selected_->stage != "loading") return;
  if (!local_wait_started_) { local_wait_started_ = selected_at_; ++revision_; }
  // Nothing is loading yet, so the load deadlines start when the copy arrives.
  selected_at_ = progress_at_ = now_;
}
void Playback::local_found(const std::string& id) {
  if (!selected_ || selected_->id != id || !local_wait_started_) return;
  local_wait_started_.reset();
  ++revision_;
}
bool Playback::select_ready(bool wrap) {
  if (!local_ready_ || state_["paused"] == true || waiting_for_refresh_activation()) return false;
  const auto& items = doc(state_["playlist"])["items"];
  auto order = state_["order"].get<std::vector<int>>();
  if (order.size() != items.size()) order.resize(items.size());
  if (state_["shuffle"] == false || order.empty()) std::iota(order.begin(), order.end(), 0);
  const auto at = std::find(order.begin(), order.end(), selected_->index);
  const size_t pos = at == order.end() ? 0 : static_cast<size_t>(at - order.begin());
  for (size_t n = 1; n < order.size(); ++n) {
    if (!wrap && pos + n >= order.size() && state_["loop"] == "none") return false;
    const int index = order[(pos + n) % order.size()];
    if (exhausted_items_.contains(index) || !allowed(items[index], state_)) continue;
    const auto loaded = loaded_item(items[index]).at("source").get<std::string>();
    if (virtual_cache_source(loaded) && !local_ready_(loaded)) continue;
    // The work on screen is always ready. Coming back to it would restart it.
    if (presented_ && presented_->cast_id == cast_id_ && presented_->index == index) continue;
    auto next = state_;
    next["index"] = index;
    persist(std::move(next));
    select(false, true);
    return true;
  }
  return false;
}
void Playback::committed(const std::string& id) {
  if (!selected_ || selected_->id != id || selected_->stage == "failed") return;
  if (selected_->navigation_committed) return;
  selected_->navigation_committed = true; selected_->stage = "committed"; ++revision_;
}
void Playback::frame_ready(const std::string& id) {
  if (selected_ && selected_->id == id && selected_->stage == "committed") {
    const bool had_overlay = !overlay().is_null();
    selected_->frame_available = true;
    if (had_overlay && overlay().is_null()) ++revision_;
  }
}
void Playback::composed(const std::string& id, uint64_t display_revision,
                        const Json* transition_stage) {
  // Only the host calls this, after submitting a frame with this configuration.
  // An old buffer/configuration acknowledgement cannot confirm a later write.
  if(!presented_||presented_->id!=id||presented_->display_revision!=display_revision)return;
  const auto& display = transition_stage ? *transition_stage : presented_->display;
  if (!composition_.is_null() && composition_.value("occurrence", "") == id &&
      composed_display_revision_ == display_revision && transition_stage_ == bool(transition_stage))
    return;
  transition_stage_ = bool(transition_stage);
  composed_display_revision_=display_revision;++composition_revision_;++revision_;
  composition_={{"occurrence",id},{"revision",composition_revision_},{"displayRevision",display_revision},{"display",display}};
}
void Playback::presented(const std::string& id) {
  if (offline_capture_active_) return;
  if (!selected_ || selected_->id != id || !selected_->navigation_committed || selected_->stage == "failed" || (presented_ && presented_->id == id)) return;
  selected_->stage = "presented"; presented_ = selected_; presented_at_ = now_; ++revision_;
  presentation_failure_=nullptr;
  if (state_["paused"] == true) {
    // A replacement may present during a pause. Count the prior paused time
    // against the retained slot clock before re-anchoring this renderer.
    if (offline_slot_started_at_) *offline_slot_started_at_ += now_ - pause_at_;
    pause_at_ = now_;
  }
  auto next = state_;
  Json record = {{"recordId", id}, {"playedAtMs", wall_ms()}, {"item", selected_->item}, {"context", selected_->context}, {"defaults", selected_->defaults}};
  record["index"] = selected_->index;
  record["castId"] = selected_->cast_id;
  next["history"].insert(next["history"].begin(), record);
  while (next["history"].size() > 100 || next["history"].dump().size()>1024*1024) next["history"].erase(next["history"].end() - 1);
  try { persist(std::move(next)); } catch (const Error&) { state_["historyIncomplete"] = true; }
}
void Playback::failed(const std::string& id, std::string reason) {
  if(presented_&&presented_->id==id&&(!selected_||selected_->id!=id)){
    // The outgoing frame has its own lifecycle while its replacement loads.
    // Retire it without retrying over, or charging the budget of, that newer
    // selection. A frozen texture is not a healthy presented occurrence.
    release_input();
    presentation_failure_={{"occurrence",id},{"generation",presented_->generation},{"error",reason}};
    presented_.reset();++revision_;return;
  }
  if (!selected_ || selected_->id != id || selected_->stage == "failed") return;
  release_input(); selected_->stage = "failed"; selected_->error = std::move(reason);
  local_wait_started_.reset();
  if (offline_capture_active_) {
    ++revision_;
    return;
  }
  recovery_error_=selected_->error;recovery_occurrence_=id;
  recovery_at_=recovery_attempt_<3?now_+(1000<<recovery_attempt_):0;
  if(!media_status_.is_null())media_status_["workerResponsive"]=false;
  if (presented_ && presented_->id == id) presented_.reset();
  ++revision_;
}
// DP-1 core 3.1-3.2 and 4.1: the item's own duration, then its override, then
// the playlist default. Zero or absent holds the slot. Resolved at the point
// of use and never written into the item, which is re-emitted as admitted.
static double authored_duration(const Json& item, const Json& defaults) {
  for (const Json* layer : {&item, item.contains("override") ? &item["override"] : nullptr, &defaults}) {
    if (!layer || !layer->is_object()) continue;
    const auto found = layer->find("duration");
    if (found != layer->end() && found->is_number()) return found->get<double>();
  }
  return 0;
}
double Playback::duration() const {
  if (!selected_) return 0;
  if (selected_->display.value("loop", true) && allows_display_override(selected_->display,"duration") && state_["settings"].contains("durationSeconds") && !state_["settings"]["durationSeconds"].is_null())
    return state_["settings"]["durationSeconds"].get<double>();
  if (selected_->item.contains("ffWorkV1")) return selected_->item.at("ffWorkV1").at("duration").get<double>();
  return authored_duration(selected_->item, selected_->defaults);
}
bool Playback::waiting_for_refresh_activation() const {
  const auto plan = state_.find("cohortPlan");
  return plan != state_.end() && !plan->is_null() && !plan->value("started", true);
}
void Playback::advance(bool skipping_failure, bool source_ended) {
  // The old list only supplies the outgoing frame. Its next slot may itself
  // be a work the refreshed source has scheduled for later.
  if (!selected_ || state_["paused"] == true) return;
  if(apply_pending_update() || waiting_for_refresh_activation())return;
  auto next = state_; const auto& items = doc(next["playlist"])["items"];
  auto order = next["order"].get<std::vector<int>>();
  if (order.size() != items.size()) { order.resize(items.size()); std::iota(order.begin(), order.end(), 0); }
  if (state_["shuffle"] == false) std::iota(order.begin(), order.end(), 0);
  auto it = std::find(order.begin(), order.end(), selected_->index);
  size_t pos = it == order.end() ? 0 : static_cast<size_t>(it - order.begin());
  for (size_t n = 0; n < order.size(); ++n) {
    if (skipping_failure || state_["loop"] != "one") {
      if (pos + 1 == order.size() && state_["loop"] == "none") return;
      pos = (pos + 1) % order.size();
    }
    if(skipping_failure && exhausted_items_.contains(order[pos]))continue;
    if (!allowed(items[order[pos]], next)) continue;
    // A timer that lands on the work already on screen (Repeat one, or the
    // only playable item) starts its next slot without replacing the
    // renderer: a generative work must not restart every slot. A source that
    // reached its end is rewound in place when its renderer can seek: a new
    // occurrence costs a worker launch, a reload and a crossfade from the
    // last frame, about a second of dead air per play-through of a short
    // clip. A renderer that cannot seek is reloaded, as on 3.1.0.
    if (!skipping_failure && order[pos] == selected_->index && presented_ &&
        presented_->id == selected_->id && selected_->stage == "presented") {
      if (!source_ended) { offline_slot_started_at_ = now_; return; }
      if (seek_) {
        try { seek_(selected_->id, 0); offline_slot_started_at_ = now_; return; }
        catch (const Error&) {}
      }
    }
    next["index"] = order[pos]; persist(std::move(next)); select(false,skipping_failure); return;
  }
}
void Playback::ended(const std::string& id) {
  // Keep a completion that raced initial pausing; tick only consumes it after
  // presentation. A retired occurrence can never advance the replacement.
  if (selected_ && selected_->id == id && (selected_->stage=="committed"||selected_->stage=="presented") && selected_->display.value("loop", true) == false) eos_pending_ = true;
}
void Playback::execute_schedule(int64_t wall_time_ms){
  const auto task=state_["schedule"];
  auto next=state_;
  Json outcome={{"id",task.value("id",uuid())},{"atMs",task["atMs"]},{"executedAtMs",wall_time_ms},
    {"instance",instance_},{"generation",generation_},{"outcome","applied"}};
  int action=0;
  try{
    auto params=task;params.erase("atMs");params.erase("clear");params.erase("id");
    action=prepare_replace(next,params);next["schedule"]=nullptr;outcome["generation"]=generation_+1;
  }catch(const Error& error){
    // A policy change can invalidate an already scheduled playlist. Retire
    // the task atomically, retain current playback, and expose the failure.
    // Leaving a permanently due task would crash/retry on every host restart.
    next=state_;next["schedule"]=nullptr;outcome["outcome"]="failed";
    outcome["error"]={{"code",error.code},{"message",error.what()}};
  }
  next["scheduleOutcome"]=outcome;persist(std::move(next));
  if(action){++generation_;cast_id_=uuid();if(action==2)select();}
}
void Playback::tick(int64_t monotonic_ms, int64_t wall_time_ms) {
  wall_now_=wall_time_ms;
  sweep_documents();
  if (!clock_started_) {
    selected_at_ = presented_at_ = pause_at_ = started_at_ = monotonic_ms;
    if (passive_softap_started_at_) passive_softap_started_at_ = monotonic_ms;
    if (offline_capture_started_at_) offline_capture_started_at_ = monotonic_ms;
    clock_started_ = true;
  }
  now_ = monotonic_ms;
  if (offline_capture_active_ && offline_capture_started_at_ &&
      now_ - *offline_capture_started_at_ >= offline_capture_lease_ms) {
    finish_offline_capture(true);
  }
  if (passive_softap_started_at_ && !passive_softap_cleared_ &&
      now_ - *passive_softap_started_at_ >= passive_softap_display_ms) {
    passive_softap_cleared_ = true;
    ++revision_;
  }
  // controld normally reports connectivity within seconds of start. If it
  // never does (crashed or stuck at boot), do not leave the wall black: start
  // as online, as the 3.1.0 player did on its own. Works load directly,
  // without controld's gateway routing; on a device that is really offline
  // they fail and the first real report re-creates the work from its kept
  // copy through the ordinary offline edge.
  if (!connectivity_known_ && now_ - started_at_ >= 15000) {
    connectivity_known_ = connectivity_assumed_ = online_ = true;
    ++revision_;
  }
  if (rejection_until_ && now_ >= rejection_until_) {
    rejection_until_ = 0;
    ++revision_;
  }
  // A native QR/approval panel can cover an already captured artwork for an
  // arbitrary time. It has loaded successfully but must not enter history or
  // start its duration until uncovered. Navigation alone still times out.
  // A work that is still receiving bytes is not stuck: a large file on a slow
  // link gets 60 seconds from its last progress, up to five minutes in all
  // (ff-player 3.1.0 waited the same way). The browser reports received
  // bytes and the media worker its liveness while loading through progress().
  // A work still waiting for its copy loads nothing yet and has its own limit.
  if (selected_ && !local_wait_started_ && !selected_->frame_available && (selected_->stage == "loading" || selected_->stage == "committed") &&
      (now_ - std::max(selected_at_, progress_at_) > 60000 || now_ - selected_at_ > 300000))
    failed(selected_->id, now_ - selected_at_ > 300000 ? "Artwork produced no presentable frame within 5 minutes"
                                                       : "Artwork produced no presentable frame within 60 seconds");
  if (offline_capture_active_) return;
  if(now_<storage_retry_at_)return;
  try {
    if (local_wait_started_ && selected_) {
      // Fetching a work by its address can take minutes. The current art stays
      // up, and after a short wait the next work that is ready goes first; the
      // order comes round to this one again. Only when nothing else can play
      // for five minutes is the viewer told.
      if (now_ - *local_wait_started_ >= 300000) {
        unarrived_works_.insert(loaded_item(selected_->item).at("source").get<std::string>());
        failed(selected_->id, "This work has not arrived from the IPFS network yet");
      } else if (now_ - *local_wait_started_ >= 15000 && now_ >= local_scan_at_ && overlay().is_null()) {
        local_scan_at_ = now_ + 5000;
        select_ready();
      }
    } else if (selected_ && selected_->stage == "failed" && recovery_at_ == 0 && !unarrived_works_.empty() &&
               local_ready_ && now_ >= local_scan_at_ && state_["paused"] == false) {
      // Every work had its turn and the viewer was told. Any of them may
      // arrive now, not only the one the list stopped on.
      local_scan_at_ = now_ + 5000;
      const auto& items = doc(state_["playlist"])["items"];
      std::set<std::string> arrived;
      for (const auto& work : unarrived_works_) if (local_ready_(work)) arrived.insert(work);
      for (size_t i = 0; i < items.size() && !arrived.empty(); ++i)
        if (arrived.contains(loaded_item(items[i]).at("source").get<std::string>())) exhausted_items_.erase(static_cast<int>(i));
      for (const auto& work : arrived) unarrived_works_.erase(work);
      if (arrived.contains(loaded_item(selected_->item).at("source").get<std::string>())) select(false, true);
      else if (!arrived.empty()) select_ready(true);
    }
    if(state_.contains("cohortPlan")&&!state_["cohortPlan"].is_null()){
      // Checked every tick, so only the activation time is computed here; the
      // cohort's item list is built when the boundary is actually crossed.
      if(active_cohort(state_["cohortPlan"],wall_time_ms)!=state_["cohortPlan"].value("activeAt",Json(nullptr))){
        auto plan=state_["cohortPlan"];Json active;auto list=cohort(plan,doc(plan["playlist"]),wall_time_ms,active);
        auto next=state_;plan["activeAt"]=active;
        Json outcome={{"id",uuid()},{"atMs",active.is_null()?Json(0):active},{"executedAtMs",wall_time_ms},{"instance",instance_},{"generation",generation_+1},{"outcome","applied"}};
        bool applied=false;
        if(!list["items"].empty())try{replace(next,{{"playlist",list},{"context",plan["context"]},{"playlistUrl",plan["playlistUrl"]}});applied=true;}
        catch(const Error& error){
          if(error.code!="content_blocked")throw;
          next=state_;outcome["outcome"]="failed";outcome["error"]={{"code",error.code},{"message",error.what()}};
          // A pending projection belongs to the previous cohort. Its slots
          // expire at this boundary even when the new cohort cannot play.
          if (!next.value("pendingUpdate", Json(nullptr)).is_null()) {
            next["updateOutcome"] = {{"id",next["pendingUpdate"]["id"]},{"outcome","failed"},{"contentBlocked",true}};
            next["pendingUpdate"] = nullptr;
          }
        }

        // A cohort boundary advances the current cast; it must not cancel a
        // later explicit schedule accepted while that cast was playing.
        next["schedule"]=state_["schedule"];
        if (applied) plan["started"] = true;
        next["cohortPlan"]=plan;next["scheduleOutcome"]=outcome;persist(std::move(next));++generation_;++revision_;
        if(applied){cast_id_=uuid();select();}
      }
    }
    if (!state_["schedule"].is_null() && state_["schedule"].value("atMs", INT64_MAX) <= wall_time_ms) {
      execute_schedule(wall_time_ms);
    }
    if(!selected_&&state_["stopped"]==false&&state_["sleeping"]==false&&!state_.value("pendingUpdate",Json(nullptr)).is_null())
      apply_pending_update();
    if (selected_ && selected_->stage == "failed" && recovery_attempt_ == 3) {
      // Exhaustion still skips failed items in repeat-one mode. Give the
      // existing frame its remaining time before applying that rule.
      const auto seconds = duration();
      const bool keep_visible_slot = offline_slot_started_at_ && presented_ &&
                                    presented_->cast_id == selected_->cast_id &&
                                    presented_->index == selected_->index && seconds > 0 &&
                                    now_ - *offline_slot_started_at_ < seconds * 1000;
      if (!state_.value("paused", false) && !state_.value("sleeping", false) && overlay().is_null() &&
          !keep_visible_slot && !exhausted_items_.contains(selected_->index)) {
        exhausted_items_.insert(selected_->index);
        try { advance(true); }
        catch (...) { exhausted_items_.erase(selected_->index); throw; }
      }
    }
    if(recovery_at_&&now_>=recovery_at_&&selected_&&selected_->stage=="failed"){
      // Selection changes clear the deadline. Reusing the playlist generation
      // preserves its trust binding; a new occurrence rejects every late
      // renderer callback and old input/seek target from the failed attempt.
      recovery_at_=0;++recovery_attempt_;select(true);
    }
    if(recovery_attempt_&&selected_&&presented_&&selected_->id==presented_->id&&now_-presented_at_>=60000){
      clear_recovery();++revision_;
    }
    if(eos_pending_ && selected_ && presented_ && selected_->id==presented_->id && state_["paused"] == false && state_["sleeping"] == false) { advance(false, true); eos_pending_=false; }
    const bool selected_presented = selected_ && presented_ && selected_->id == presented_->id;
    if (selected_ && (selected_presented || (offline_slot_started_at_ && overlay().is_null())) &&
        (selected_->stage != "failed" || recovery_attempt_ < 3) &&
        state_["paused"] == false && state_["sleeping"] == false && duration() > 0 &&
        now_ - offline_slot_started_at_.value_or(presented_at_) >= duration() * 1000)
      advance();
  }catch(const Error& error){
    // A timer is not a request with an error reply. Preserve live playback and
    // the command socket, report the failure in snapshots/UI, and retry at a
    // bounded cadence instead of exiting or hammering an unwritable database.
    if(error.code!="storage_unavailable"&&error.code!="storage_limit")throw;
  }
}
}
