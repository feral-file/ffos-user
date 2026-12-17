#include "ff/playback.hpp"
#include "ff/media_kind.hpp"
#include <filesystem>
#include <iostream>
#include <set>

namespace {
void check(bool condition,const char* reason){if(!condition)throw std::runtime_error(reason);}
ff::Json playlist(){return {{"items",{{{"source","https://example.org/work"},{"duration",0}}}}};}

void check_offline_slot_timing(const std::filesystem::path& directory) {
  ff::Store store((directory / "offline-slot.sqlite").string());
  ff::Playback p(store);
  auto timed = playlist();
  timed["items"][0]["duration"] = 10;
  timed["items"].push_back({{"source", "https://example.org/next"}, {"duration", 10}});
  auto tick = [&](int64_t now) { p.tick(now, now); };
  auto present = [&] {
    auto id = p.desired()->id;
    p.committed(id);
    p.presented(id);
    return id;
  };
  auto connectivity = [&](bool online) {
    p.command("connectivity.set", {{"online", online}});
  };

  tick(1000);
  connectivity(true);
  p.command("playback.replace", {{"playlist", timed}});
  const auto original = present();
  tick(5000);
  connectivity(false);
  const auto replacement = p.desired()->id;
  check(replacement != original && p.visible() && p.visible()->id == original,
        "Going offline must replace the renderer and retain the outgoing frame");
  check(!p.offline_playback_degraded(), "Healthy retained artwork must not show an offline error");
  tick(6000);
  p.command("playback.pause", {{"paused", true}});
  p.failed(replacement, "Remote source unavailable");
  check(p.offline_playback_degraded(), "A failed load while offline must show the network warning");
  tick(13000);
  check(p.desired()->index == 0, "Offline retries must respect pause");
  check(p.offline_playback_degraded(), "Retrying a failed offline load must keep the warning visible");
  p.command("playback.pause", {{"paused", false}});
  tick(17999);
  check(p.desired()->index == 0, "Pause must extend the original slot deadline");
  tick(18000);
  check(p.desired()->index == 1, "A previously displayed slot must advance on time through offline retries");
  p.failed(replacement, "Late failure from first slot");
  check(!p.offline_playback_degraded(), "An old failure must not label the next slot");
  tick(29000);
  check(p.desired()->index == 1, "A slot that never reached the panel must get its own recovery window");
  p.failed(p.desired()->id, "Remote source unavailable");
  check(p.offline_playback_degraded(), "The next failed artwork must show the network warning");
  connectivity(true);
  check(!p.offline_playback_degraded(), "The network warning must clear on reconnection");
  p.failed(p.desired()->id, "Decoder error while online");
  check(!p.offline_playback_degraded(), "Online failures must keep their own artwork error");

  tick(30000);
  p.command("playback.select", {{"index", 0}});
  present();
  tick(32000);
  p.command("playback.pause", {{"paused", true}});
  tick(33000);
  connectivity(false);
  tick(34000);
  present();
  check(!p.offline_playback_degraded(), "Successful offline replay must keep displaying without a warning");
  tick(35000);
  p.command("playback.pause", {{"paused", false}});
  tick(42999);
  check(p.desired()->index == 0, "A successful offline reload must not shorten the slot");
  tick(43000);
  check(p.desired()->index == 1, "Reloading while paused must preserve the original slot plus paused time");

  tick(50000);
  connectivity(true);
  p.command("playback.select", {{"index", 0}});
  p.command("playback.mode", {{"loop", "one"}});
  const auto retained = present();
  tick(51000);
  connectivity(false);
  for (const int64_t time : {51000, 52000, 54000, 58000}) {
    tick(time);
    p.failed(p.desired()->id, "Immediate offline cache miss");
  }
  tick(59999);
  check(p.visible() && p.visible()->id == retained && p.desired()->index == 0,
        "Fast failures must leave the visible artwork in its slot until the deadline");
  tick(60000);
  check(p.desired()->index == 1, "An exhausted replacement must skip at the deadline even in repeat-one");

  for (const auto& source : {std::string("data:image/png;base64,AA=="),
                             std::string("file://") + ff::local_artworks + "missing.png"}) {
    auto local = playlist();
    local["items"][0]["source"] = source;
    p.command("playback.replace", {{"playlist", local}});
    p.failed(p.desired()->id, "Local artwork unavailable");
    check(!p.offline_playback_degraded(), "Known local artwork errors must remain visible while offline");
  }
}
}
// A work read by its IPFS address can take minutes to arrive. The art on screen
// stays, works that are ready go first, and waiting is never a failed load.
void check_waiting_for_local_copies(const std::filesystem::path& directory) {
  ff::Store store((directory / "local-wait.sqlite").string());
  ff::Playback p(store);
  std::set<std::string> stored;
  p.set_local_ready([&](const std::string& source) { return stored.contains(source); });
  auto tick = [&](int64_t now) { p.tick(now, now); };
  auto local = [](const std::string& name) { return "https://" + name + ".ipfs.invalid/"; };
  auto item = [&](const std::string& name) {
    return ff::Json{{"source", "https://ipfs.io/ipfs/" + name}, {"ffLocalSource", local(name)}, {"duration", 10}};
  };
  // What the host does each time it looks for the selected work.
  auto look = [&] {
    const auto id = p.desired()->id;
    if (!stored.contains(ff::loaded_item(p.desired()->item)["source"])) { p.awaiting_local(id); return false; }
    p.local_found(id);
    p.committed(id);
    p.presented(id);
    return true;
  };
  tick(0);
  p.command("connectivity.set", {{"online", true}});
  p.command("playback.replace", {{"playlist", {{"items", {item("a"), item("b"), item("c")}}}}});
  check(p.desired()->item["source"] == "https://ipfs.io/ipfs/a", "A work keeps its own source");
  stored.insert(local("a"));
  check(look(), "A stored work plays at once");
  const auto first = p.visible()->id;
  tick(10000);
  check(p.desired()->index == 1 && !look() && p.awaiting_local(), "The next work waits for its copy");
  for (int64_t now = 11000; now <= 130000; now += 1000) { tick(now); look(); }
  check(p.desired()->index == 1 && p.desired()->stage == "loading" && p.visible() && p.visible()->id == first,
        "With nothing else ready the art on screen stays and no load deadline fires");
  stored.insert(local("c"));
  tick(140000);
  check(p.desired()->index == 2 && p.visible()->id == first, "A work that is ready goes ahead of one that is not");
  check(look() && !p.awaiting_local(), "The ready work is shown");
  stored.insert(local("b"));
  tick(150000); check(look() && p.desired()->index == 0, "The order goes on");
  tick(160000); check(look() && p.desired()->index == 1, "And comes round to the work that was not ready");

  p.command("playback.replace", {{"playlist", {{"items", {item("lost")}}}}});
  check(!look(), "A lone work waits");
  tick(400000); look();
  tick(470000);
  check(p.desired()->stage == "failed" && p.snapshot()["recovery"]["lastError"].get<std::string>().find("IPFS") != std::string::npos,
        "After five minutes with nothing to show the viewer is told");
  for (int64_t now = 471000; now < 2400000; now += 1000) { tick(now); if (p.desired()->stage == "loading") look(); }
  check(p.desired()->stage == "failed", "The retries end");
  stored.insert(local("lost"));
  tick(2406000);
  check(p.desired()->stage == "loading" && look(), "It plays when it arrives after all");

  // Both give up with neither here. Whichever arrives first plays, though the
  // list stopped on the other.
  for (const auto* loop : {"playlist", "none"}) {
    int64_t now = 3000000;
    if (std::string(loop) == "none") now = 8000000;
    tick(now);
    const auto a = std::string("late-a-") + loop, b = std::string("late-b-") + loop;
    p.command("playback.replace", {{"playlist", {{"items", {item(a), item(b)}}}}});
    p.command("playback.mode", {{"loop", loop}});
    for (const auto end = now + 3000000; now < end; now += 1000) {
      tick(now);
      if (p.desired()->stage == "loading") look();
    }
    check(p.desired()->stage == "failed", "Both works are given up on");
    const bool on_b = p.desired()->index == 1;
    stored.insert(local(on_b ? a : b));
    tick(now += 6000);
    check(p.desired()->index == (on_b ? 0 : 1) && p.desired()->stage == "loading" && look(),
          "The other work plays when its copy arrives");
  }

  // A refresh can drop works that were given up on. What is left still plays
  // when it arrives, wherever it moved to.
  {
    int64_t now = 13000000;
    tick(now);
    p.command("playback.mode", {{"loop", "playlist"}});
    p.command("playback.replace", {{"playlist", {{"items", {item("gone"), item("left")}}}}});
    for (const auto end = now + 3000000; now < end; now += 1000) {
      tick(now);
      if (p.desired()->stage == "loading") look();
    }
    check(p.desired()->stage == "failed", "Both works are given up on before the refresh");
    p.command("playback.update", {{"items", {item("left")}}});
    for (const auto end = now + 1500000; now < end; now += 1000) {
      tick(now);
      if (p.desired()->stage == "loading") look();
    }
    check(p.desired()->index == 0 && p.desired()->item["source"] == "https://ipfs.io/ipfs/left", "The refreshed list is in force");
    stored.insert(local("gone"));
    stored.insert(local("left"));
    tick(now += 6000);
    check(p.desired()->stage == "loading" ? look() : false, "The remaining work plays when it arrives");
  }

  auto refused = [&](ff::Json value) {
    auto bad = item("x");
    bad["ffLocalSource"] = std::move(value);
    try { p.command("playback.replace", {{"playlist", {{"items", {bad}}}}}); } catch (const ff::Error&) { return true; }
    return false;
  };
  check(refused("https://example.org/") && refused(7) && refused("https://a.onchfs.invalid/"),
        "Only an IPFS copy can stand in for a source");
}

int main(){
  auto directory=std::filesystem::temp_directory_path()/("ff-recovery-test-"+ff::uuid());
  std::filesystem::create_directory(directory);
  try{
    check_waiting_for_local_copies(directory);
    ff::Store store((directory/"state.sqlite").string());ff::Playback p(store);
    auto expect_no_artwork=[&]{
      auto before=p.snapshot();bool refused=false;
      try{p.command("playback.refresh",ff::Json::object());}catch(const ff::Error& e){refused=e.code=="no_artwork";}
      check(refused&&p.snapshot()==before,"Refresh without artwork must reject without changing state");
    };
    expect_no_artwork();
    p.tick(0,0);p.command("playback.replace",{{"playlist",playlist()}});
    auto covered=p.desired()->id;p.committed(covered);p.frame_ready(covered);
    p.command("overlay.set",{{"owner","setup"},{"state","joining"}});p.tick(120000,120000);
    check(p.desired()->id==covered&&p.desired()->stage=="committed"&&!p.visible(),"Ready artwork covered by setup must not time out or claim presentation");
    check(p.state()["history"].empty(),"Covered artwork must not enter history");
    check(p.media_paused(covered),"Incoming media must wait for uncovered presentation");
    p.command("overlay.set",{{"owner","setup"},{"state","ready"}});p.presented(covered);
    check(p.visible()&&p.state()["history"].size()==1,"Uncovering captured artwork must permit presentation");
    check(!p.media_paused(covered),"Presentation must release initial media hold");
    auto short_media=playlist();short_media["items"][0]["display"]={{"loop",false}};
    short_media["items"].push_back({{"source","https://example.org/next"},{"duration",0}});
    p.command("playback.replace",{{"playlist",short_media}});auto early=p.desired()->id;
    p.committed(early);p.frame_ready(early);p.ended(early);p.tick(120001,120001);
    check(p.desired()->id==early,"Early EOS must wait for first uncovered presentation");
    p.presented(early);p.tick(120002,120002);
    check(p.desired()->id!=early&&p.desired()->index==1,"Retained EOS must progress after presentation");
    auto next=p.desired()->id;p.committed(next);p.presented(next);p.ended(early);p.tick(120003,120003);
    check(p.desired()->id==next,"Retired EOS must not advance the replacement");
    p.command("playback.replace",{{"playlist",playlist()}});covered=p.desired()->id;p.committed(covered);p.tick(181001,181001);
    check(p.desired()->stage=="failed","Navigation without captured frame must still time out");
    int releases=0;p.set_input_handler([&](const ff::Json& e){if(e["kind"]=="releaseAll")++releases;});
    p.tick(1000,1000);p.command("playback.replace",{{"playlist",playlist()}});
    const auto generation=p.generation();const auto instance=p.instance();
    auto failed=p.desired()->id;p.committed(failed);p.presented(failed);
    p.failed(failed,"Decoder terminated");auto revision=p.revision();
    p.failed(failed,"Duplicate callback");check(p.revision()==revision,"Duplicate failure must not consume retries");
    check(!p.visible()&&releases>0,"Failed target must release input and presentation");
    int64_t now=1000;
    for(int attempt=1;attempt<=3;++attempt){
      const int delay=1000<<(attempt-1);
      p.tick(now+delay-1,now+delay-1);check(p.desired()->id==failed,"Recovery must respect backoff");
      now+=delay;p.tick(now,now);
      auto current=p.desired()->id;
      check(current!=failed&&p.desired()->stage=="loading","Retry must create a distinct loading occurrence");
      check(p.instance()==instance&&p.generation()==generation,"Renderer recovery must retain host and playlist generation");
      p.committed(failed);p.presented(failed);p.failed(failed,"Late failure");
      check(p.desired()->id==current&&p.desired()->stage=="loading"&&!p.visible(),"Late callbacks must not affect replacement");
      // Brief successful frames must not replenish the retry budget.
      p.committed(current);p.presented(current);p.failed(current,"Decoder terminated");failed=current;
    }
    p.tick(now+120000,now+120000);
    check(p.desired()->id==failed&&p.desired()->stage=="failed","Repeated failures must stop after three retries");
    check(p.snapshot()["recovery"]["exhausted"]==true,"Exhaustion must reach protocol clients");
    p.command("playback.refresh",ff::Json::object());auto manual=p.desired()->id;
    check(manual!=failed&&p.snapshot()["recovery"]["attempt"]==0,"Explicit refresh must begin a new recovery budget");
    p.failed(manual,"Temporary load failure");p.command("playback.sleep",{{"sleeping",true}});
    p.tick(now+130000,now+130000);check(!p.desired(),"Sleep must cancel pending renderer recovery");
    p.command("playback.sleep",{{"sleeping",false}});manual=p.desired()->id;p.failed(manual,"Temporary failure");
    p.tick(now+131000,now+131000);manual=p.desired()->id;p.committed(manual);p.presented(manual);
    p.tick(now+191000,now+191000);
    check(p.snapshot()["recovery"]["attempt"]==0,"Sixty seconds of presentation must restore the recovery budget");
    p.failed(manual,"Later independent failure");p.command("playback.stop",ff::Json::object());
    p.tick(now+200000,now+200000);check(!p.desired(),"Stop must cancel pending recovery");
    p.command("playback.replace",{{"playlist",playlist()}});auto outgoing=p.desired()->id;
    p.committed(outgoing);p.presented(outgoing);
    auto replacement=playlist();replacement["items"][0]["id"]="replacement-work";
    p.command("playback.replace",{{"playlist",replacement}});auto incoming=p.desired()->id;
    auto before_release=releases;p.failed(outgoing,"Outgoing renderer terminated");
    check(!p.visible()&&releases>before_release,"Failed outgoing artwork must retire and release its input");
    check(p.desired()->id==incoming&&p.desired()->stage=="loading","Outgoing failure must not change incoming selection");
    check(p.snapshot()["presentationFailure"]["occurrence"]==outgoing,"Outgoing failure must remain observable under its own identity");
    check(p.snapshot()["recovery"]["pending"]==false&&p.snapshot()["recovery"]["attempt"]==0,"Outgoing failure must not charge incoming recovery budget");
    revision=p.revision();p.failed(outgoing,"Duplicate");check(p.revision()==revision,"Retired outgoing callback must be ignored");
    p.committed(incoming);p.presented(incoming);
    check(p.snapshot()["presentationFailure"].is_null(),"New presentation must clear outgoing failure");
    // The device-wide permission is the only source of an autoplay hold.
    auto held=playlist();held["items"][0]["id"]="held-work";
    p.command("artworkPermissions.set",{{"autoplay",false}});
    p.command("playback.replace",{{"playlist",held}});check(p.media_paused(),"Fixture must begin on autoplay hold");
    p.command("playback.pause",{{"paused",false}});check(!p.media_paused(),"Resume must release autoplay hold");
    p.failed(p.desired()->id,"Temporary decoder failure");p.tick(now+201000,now+201000);
    check(!p.media_paused(),"Automatic recovery must preserve explicit resume of autoplay-disabled media");
    p.command("artworkPermissions.set",{{"autoplay",true}});
    p.command("playback.sleep",{{"sleeping",true}});expect_no_artwork();
    p.command("playback.sleep",{{"sleeping",false}});p.command("playback.stop",ff::Json::object());expect_no_artwork();
    auto mixed=playlist();mixed["items"].push_back({{"source","https://example.org/healthy"},{"duration",0}});
    p.command("playback.replace",{{"playlist",mixed}});
    int64_t clock=now+201000;
    for(int item=0;item<2;++item){
      check(p.desired()->index==item,"An exhausted work must yield to a later work");
      for(int attempt=0;attempt<=3;++attempt){
        p.failed(p.desired()->id,"Broken source");
        clock+=8000;p.tick(clock,clock);
      }
    }
    auto last=p.desired()->id;p.tick(clock+60000,clock+60000);
    check(p.desired()->id==last && p.snapshot()["recovery"]["exhausted"]==true,"An all-broken list must stop");
    auto added=mixed["items"];added.push_back({{"source","https://example.org/added"},{"duration",0}});
    p.command("playback.update",{{"items",added}});p.tick(clock+61000,clock+61000);
    check(p.desired()->index==2,"Refreshed list must release exhausted selection");
    clock+=61000;
    for(int attempt=0;attempt<=3;++attempt){
      p.failed(p.desired()->id,"Unavailable");clock+=8000;
      if(attempt<3)p.tick(clock,clock);
    }
    p.command("playback.update",{{"items",ff::Json::array({{{"source","https://example.org/new"}}})}});
    p.tick(clock,clock);
    check(p.desired()->item["source"]=="https://example.org/new","Refresh can replace an exhausted occurrence");
    p.committed(p.desired()->id);p.presented(p.desired()->id);
    p.command("connectivity.set",{{"online",false}});
    p.command("overlay.set",{{"owner","setup"},{"state","connecting"}});
    p.command("playback.replace",{{"playlist",mixed}});
    check(p.overlay().is_null(),"An existing presentation must let the offline advisory yield");
    for(int attempt=0;attempt<=3;++attempt){
      p.failed(p.desired()->id,"Offline cache miss");clock+=8000;p.tick(clock,clock);
    }
    check(p.desired()->index==1,"A yielded advisory must allow failed offline artwork to advance");
    check_offline_slot_timing(directory);
    std::filesystem::remove_all(directory);std::cout<<"Bounded renderer recovery checks passed\n";
  }catch(const std::exception& error){std::filesystem::remove_all(directory);std::cerr<<error.what()<<'\n';return 1;}
}
