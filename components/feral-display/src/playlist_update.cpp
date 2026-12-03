#include "ff/playback.hpp"
#include "ff/sha256.hpp"
#include <algorithm>
#include <numeric>
#include <random>

namespace ff {
namespace {
// Match duplicate slots by ordinal within the same source and cache identity.
// ID-only fallback is only for source replacement / fresh policy labels.
int match_slot(const Json& old_items, int old_index, const Json& items, bool source = true) {
  if(old_index<0||old_index>=static_cast<int>(old_items.size()))return -1;
  const auto& item=old_items[old_index];
  const auto same=[&](const Json& candidate){
    if(candidate.value("id","")!=item.value("id",""))return false;
    return source ? candidate["source"] == item["source"] &&
                    candidate.value("ffCapsuleId", "") == item.value("ffCapsuleId", "") :
                    !item.value("id","").empty();
  };
  int ordinal=0;
  for(int i=0;i<old_index;++i)if(same(old_items[i]))++ordinal;
  for(size_t i=0;i<items.size();++i)if(same(items[i])&&ordinal--==0)return static_cast<int>(i);
  return -1;
}

const Json& refreshed_slot(const Json& old, int index, const Json& items) {
  int mapped = match_slot(old, index, items);
  if (mapped < 0) mapped = match_slot(old, index, items, false);
  return mapped < 0 ? old[index] : items[mapped];
}
}

bool Playback::held_slot_blocked(const Json& playlist, int index, const Json& state) const {
  if (!waiting_for_refresh_activation()) return false;
  const auto& plan = state["cohortPlan"];
  return !allowed(refreshed_slot(playlist["items"], index, plan["playlist"]["items"]),
                  {{"policy", state["policy"]}, {"context", plan["context"]}});
}

bool Playback::refresh_blocks(const Occurrence& occurrence, const Json& items, const Json& policy) const {
  return !allowed(refreshed_slot(occurrence.playlist["items"], occurrence.index, items), policy);
}

void Playback::refresh_boot(Json& next, const Json& old_playlist, const Json& refreshed,
                            const std::string& context, const Json& plan) {
  auto& saved = next["boot"];
  if (saved.is_null()) return;
  const auto& previous = saved["playlist"];
  if (previous != old_playlist && (old_playlist.value("id","").empty() ||
      old_playlist["id"] != previous.value("id",""))) return;
  if (saved.contains("index")) {
    const int index = saved["index"].get<int>();
    int mapped = match_slot(previous["items"], index, refreshed["items"]);
    if (mapped < 0) mapped = match_slot(previous["items"], index, refreshed["items"], false);
    saved["index"] = std::max(mapped, 0);
  }
  saved["playlist"] = refreshed;
  saved["context"] = context;
  if (plan.is_null()) saved.erase("activationTimes");
  else saved["activationTimes"] = plan["activationTimes"];
}

void Playback::update_order(Json& next,int index) const {
  std::vector<int> order(next["playlist"]["items"].size());
  std::iota(order.begin(),order.end(),0);
  if(next["shuffle"]==true&&!order.empty()){
    std::iter_swap(order.begin(),order.begin()+index);
    std::mt19937 random(std::random_device{}());
    std::shuffle(order.begin()+1,order.end(),random);
  }
  next["index"]=index;next["order"]=order;
}

Json Playback::update_playlist(const Json& p,const Json& plan) {
  fields(p,{"items","context","retireBlockedCurrent"});
  const Json no_plan=nullptr;
  const auto& previous_plan=state_.contains("cohortPlan")?state_["cohortPlan"]:no_plan;
  const bool timed_owner=!previous_plan.is_null();
  require(timed_owner||!state_["playlist"].is_null(),"invalid_params","No playlist to update");
  require(p.contains("items"),"invalid_params","Missing items");
  if(p.contains("retireBlockedCurrent"))require(p["retireBlockedCurrent"].is_boolean(),"invalid_params","Expected retirement flag");
  const auto& source=timed_owner?previous_plan["playlist"]:state_["playlist"];
  auto playlist=source;playlist["items"]=p["items"];
  validate_playlist(playlist);
  const auto& source_context=timed_owner?previous_plan["context"]:state_["context"];
  auto context=p.value("context",source_context.get<std::string>());
  require(context=="curated"||context=="personal","invalid_params","Invalid content context");
  // A source refresh cannot widen a curated cast's trust domain.
  require(source_context!="curated"||context!="personal","invalid_params","Refresh cannot reclassify curated playback as personal");
  const Json empty=Json::array();
  const auto& old_items=state_["playlist"].is_null()?empty:state_["playlist"]["items"];
  const auto& items=playlist["items"];
  const bool unchanged=old_items==items&&state_["context"]==context;
  if(!unchanged || source["items"]!=items){playlist.erase("signature");playlist.erase("signatures");}
  auto next=state_;next["context"]=context;
  if(timed_owner)next["playlistUrl"]=previous_plan["playlistUrl"];
 const bool plan_changed=state_.value("cohortPlan",Json(nullptr))!=plan;
 next["cohortPlan"]=plan;
  const auto& labels = plan.is_null() ? items : plan["playlist"]["items"];
  const bool retire_selected=selected_&&refresh_blocks(*selected_,labels,next);
  // An outgoing occurrence from a different cast keeps its own context and
  // labels; this refresh has no authority to relabel that other document.
  const bool same_presented=presented_&&presented_->cast_id==cast_id_;
  const bool retire_presented=same_presented&&refresh_blocks(*presented_,labels,next);
  const bool retire=p.value("retireBlockedCurrent",false)||retire_selected||retire_presented;
  bool any=items.empty();for(const auto& item:items)any|=allowed(item,next);
  // When fresh labels block the current work, retirement must not be undone
  // by an all-blocked replacement. Retain that intent for future policy relax.
  require(any||retire,"content_blocked","No refreshed item is allowed; current playback retained");
  int index=match_slot(old_items,state_["index"].get<int>(),items);
  const bool keep=index>=0&&selected_&&!retire&&state_["context"]==context;
  const bool can_finish = plan.is_null() || (presented_ && selected_ && presented_->id == selected_->id);
  const bool defer=can_finish&&!items.empty()&&selected_&&!retire&&index<0&&
    match_slot(old_items,state_["index"].get<int>(),items,false)<0&&state_["context"]==context;
  auto id=uuid();
  next["pendingUpdate"]=nullptr;
  next["updateOutcome"]={{"id",id},{"outcome",defer?"deferred":"applied"},{"contentBlocked",!any}};
  refresh_boot(next, source,
               plan.is_null() ? playlist : plan["playlist"], context, plan);
  if(defer){
    if (!plan.is_null()) next["cohortPlan"]["started"] = false;
    next["pendingUpdate"]={{"id",id},{"playlist",playlist},{"context",context}};
  }else{
    next["playlist"]=playlist;
    if(index<0)index=match_slot(old_items,state_["index"].get<int>(),items,false);
    if(index<0)index=0;
    if(!items.empty()&&!allowed(items[index],next)){
      for(size_t n=0;n<items.size();++n){auto at=(index+n)%items.size();if(allowed(items[at],next)){index=static_cast<int>(at);break;}}
    }
    if(!unchanged)update_order(next,index);
    if(items.empty())next["stopped"]=true;
    // An explicit stop cancels the plan. A surviving timed owner can resume
    // its automatically retired slot when a refresh advances activation.
    else if(timed_owner)next["stopped"]=false;
  }
  persist(std::move(next));
  // Identical refreshes cancel a deferred update without remounting, changing
  // mode/order or invalidating current trust bindings.
  if(!unchanged||plan_changed){
    ++generation_;
    // Failed slots are indices in the previous ordering. A refreshed playlist
    // can replace a broken work or append its first playable successor.
    exhausted_items_.clear();
  }
  if(retire_presented||p.value("retireBlockedCurrent",false)){release_input();presented_.reset();}
  // Hashed once here, not per occurrence: a refresh is rare, a snapshot is not.
  const auto refreshed_text=playlist.dump();
  const auto refreshed_digest=sha256_hex(refreshed_text);const auto refreshed_bytes=refreshed_text.size();
  auto amend=[&](Occurrence& o){
    int mapped=match_slot(o.playlist["items"],o.index,items);
    if(mapped<0)return;
    o.index=mapped;o.item=items[mapped];o.playlist=playlist;o.generation=generation_;o.context=context;
    // The occurrence now holds the refreshed document; its identity follows.
    o.playlist_digest=refreshed_digest;o.playlist_bytes=refreshed_bytes;
    refresh_display(o);
  };
  if(!defer){
    if(keep){amend(*selected_);if(same_presented&&presented_)amend(*presented_);}
    else select();
  }
  return {{"outcome",defer||(!keep&&selected_)?"accepted":"applied"},{"generation",generation_},
    {"revision",revision_},{"occurrence",selected_?Json(selected_->id):Json(nullptr)},{"updateId",id}};
}

bool Playback::apply_pending_update(std::optional<int> requested_slot){
  const auto pending=state_.value("pendingUpdate",Json(nullptr));
  if(pending.is_null())return false;
  auto next=state_;next["playlist"]=pending["playlist"];next["context"]=pending["context"];
  next["pendingUpdate"]=nullptr;
  next["updateOutcome"]={{"id",pending["id"]},{"outcome","applied"},{"contentBlocked",false}};
  const auto& items=next["playlist"]["items"];
  bool any=items.empty();int index=0;
  if (requested_slot) {
    // Controller indices refer to the visible cast; resolve its slot in the eligible projection.
    const auto& plan = state_["cohortPlan"];
    const int full_index = match_slot(state_["playlist"]["items"], *requested_slot, plan["playlist"]["items"]);
    const auto& times = plan["activationTimes"];
    const auto eligible = [&](const Json& time) { return time.is_null() || time == plan["activeAt"]; };
    require(full_index >= 0 && eligible(times[full_index]), "invalid_params", "Selected work is outside the eligible cohort");
    index = static_cast<int>(std::count_if(times.begin(), times.begin() + full_index, eligible));
    require(allowed(items[index], next), "content_blocked", "Selected work is blocked");
    any = true;
  } else {
    for(size_t n=0;n<items.size();++n)if(allowed(items[n],next)){any=true;index=static_cast<int>(n);break;}
  }
  if(!any){
    // A later policy change can invalidate the queued projection. Expose that
    // terminal result; never repeatedly try the same invalid update each tick.
    next=state_;next["pendingUpdate"]=nullptr;
    next["updateOutcome"]={{"id",pending["id"]},{"outcome","failed"},{"contentBlocked",true}};
    persist(std::move(next));return false;
  }
  if (!next.value("cohortPlan", Json(nullptr)).is_null()) next["cohortPlan"]["started"] = true;
  update_order(next,index);if(items.empty())next["stopped"]=true;
  persist(std::move(next));++generation_;select();return true;
}
}
