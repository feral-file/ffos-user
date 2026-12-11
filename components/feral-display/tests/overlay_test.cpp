#include "ff/stage_ease.hpp"
#include "ff/pointer_ease.hpp"
#include "ff/device_ui.hpp"
#include "ff/overlay.hpp"
#include "ff/playback.hpp"
#include <cmath>
#include <filesystem>
#include <iostream>

namespace {
void check(bool condition,const char* message){if(!condition)throw std::runtime_error(message);}
ff::Json setup(const std::string& state,ff::Json fields=ff::Json::object()){return {{"owner","setup"},{"state",state},{"fields",fields}};}
}
int main(){
  {
    // Narration that paints nothing does not hold the wall, but an empty
    // screen keeps the setup artwork until setup hides or a work is selected.
    auto path=(std::filesystem::temp_directory_path()/("ff-setup-"+ff::uuid()+".sqlite")).string();
    {
      ff::Store store(path);ff::Playback p(store);p.tick(1000,1000);
      p.command("overlay.set",{{"owner","setup"},{"state","finalizing"}});
      if(!p.overlay().is_null()||!p.setup_active())throw std::runtime_error("Narration keeps the setup artwork without a panel");
      p.command("playback.replace",{{"playlist",{{"items",ff::Json::array({{{"source","https://example.org/a"}}})}}}});
      if(p.setup_active())throw std::runtime_error("A saved work replaces the setup artwork under narration");
      p.command("overlay.set",{{"owner","setup"},{"state","joining"}});
      if(p.overlay().is_null()||!p.setup_active())throw std::runtime_error("A setup panel is setup-active");
      p.command("overlay.set",{{"owner","setup"},{"state","hidden"}});
      if(p.setup_active())throw std::runtime_error("Hidden ends setup");
    }
    std::filesystem::remove(path);
  }

  {
    // Margin and background ease on the work being shown; anything else snaps.
    ff::StageEase ease;
    const ff::Bounds full{0,0,1920,1080}, inset{96,54,1728,972};
    auto first=ease.step("a",1920,1080,full,0x000000,1000);
    if(first.bounds.width!=1920||first.phase!=1)throw std::runtime_error("First frame of a work must snap");
    auto start=ease.step("a",1920,1080,inset,0xffffff,2000);
    if(start.bounds.width!=1920||start.red!=0||start.phase!=0)throw std::runtime_error("An ease starts from what was drawn");
    auto mid=ease.step("a",1920,1080,inset,0xffffff,2100);
    if(mid.bounds.width>=1920||mid.bounds.width<=1728||mid.red<=0||mid.red>=1||mid.phase<=0||mid.phase>=1)
      throw std::runtime_error("An ease is between its ends at 100 ms");
    auto end=ease.step("a",1920,1080,inset,0xffffff,2200);
    if(end.bounds.width!=1728||end.bounds.x!=96||end.red!=1||end.phase!=1)throw std::runtime_error("An ease ends at 200 ms");
    ease.step("a",1920,1080,full,0xffffff,3000);
    auto retarget=ease.step("a",1920,1080,inset,0xffffff,3100);
    if(retarget.bounds.width>=1920||retarget.bounds.width<=1728)throw std::runtime_error("A retarget continues from the eased position");
    {
      // Native media stays host-composited until its stage has come to rest.
      ff::StageEase hold;
      if(hold.unsettled("m",full,0))throw std::runtime_error("An untracked work is never held");
      hold.step("m",1920,1080,inset,0xffffff,1000);
      if(!hold.unsettled("m",full,0))throw std::runtime_error("A new target holds before the ease has seen it");
      hold.step("m",1920,1080,full,0x000000,2000);hold.step("m",1920,1080,full,0x000000,2004);
      if(!hold.unsettled("m",full,0))throw std::runtime_error("A running ease holds direct presentation");
      hold.step("m",1920,1080,full,0x000000,2200);
      if(hold.unsettled("m",full,0))throw std::runtime_error("A finished ease releases it");
      hold.step("",1920,1080,full,0x000000,2300);
      if(hold.unsettled("m",full,0))throw std::runtime_error("A work presented directly is not held again");
    }
    auto other=ease.step("b",1920,1080,full,0x000000,3150);
    if(other.bounds.width!=1920||other.red!=0||other.phase!=1)throw std::runtime_error("Another work snaps");
    auto resized=ease.step("b",1280,720,{0,0,1280,720},0x000000,3160);
    if(resized.bounds.width!=1280||resized.phase!=1)throw std::runtime_error("A resized output snaps");
  }

 auto directory=std::filesystem::temp_directory_path()/("ff-overlay-test-"+ff::uuid());std::filesystem::create_directory(directory);
 try {
  ff::Store store((directory/"state.sqlite").string());ff::Playback p(store);
  // 3.1.0 SetupOverlay paints a panel only when the person has to do
  // something or has to not do something. Narration-only states are admitted
  // and paint nothing: no text, no code and no dimmer.
  for(auto state:{"joining","updating","factory_reset"}){
   auto request=setup(state);p.command("overlay.set",request);
   check(!ff::overlay_panel(request).empty(),"A setup state that asks something of the person needs native copy");
  }
  for(auto state:{"scanning","connecting","finalizing","join_failed","setup_error"}){
   auto request=setup(state,{{"reason","Wrong password"}});p.command("overlay.set",request);
   check(ff::overlay_panel(request).empty(),"Narration-only setup states must paint nothing");
  }
  check(ff::overlay_panel(setup("ready")).empty()&&ff::overlay_panel(setup("hidden")).empty(),"Cleared setup paints nothing");
  check(ff::overlay_panel(setup("joining")).before_qr.front().markup=="Connecting to Wi-Fi","Joining keeps its 3.1.0 title");
  p.tick(1000, 1000);
  p.command("display.rejected", ff::Json::object());
  check(p.display_rejected(), "A rejected request must reach the presentation layer");
  p.tick(9000, 9000);
  check(!p.display_rejected(), "The failure notice must expire over the previous artwork");
  p.command("overlay.set", setup("joining", {{"version", "3.1.0"}}));
  auto wifi=setup("softap_qr",{{"ssid","FF1: test;"},{"password","p\\;\""},{"portal_url","http://10.42.0.1/"}});
  p.command("overlay.set",wifi);
  check(ff::overlay_panel(wifi).qr=="WIFI:T:WPA;S:FF1\\: test\\;;P:p\\\\\\;\\\";;","Wi-Fi QR must escape credentials");
  const auto join_panel=ff::overlay_panel(wifi);
  check(join_panel.before_qr.size()==1&&join_panel.before_qr.front().markup=="Scan the QR code, then follow your phone's prompt to connect","Join title follows 3.1.0");
  check(join_panel.after_qr.size()==1&&join_panel.after_qr.front().markup=="Nothing opened? Wi-Fi Settings → <b>FF1: test;</b>\nPassword <b>p\\;\"</b> · Keep connected\nStill stuck? Mobile data/VPN off → <b>http://10.42.0.1/</b>","Join fallback lines follow 3.1.0");
  wifi["fields"]["client_attached"]=true;
  const auto attached=ff::overlay_panel(wifi);
  check(attached.qr==join_panel.qr&&attached.before_qr.front().markup==join_panel.before_qr.front().markup&&
        attached.after_qr.front().markup==join_panel.after_qr.front().markup,"A phone on the hotspot must not change the join panel");
  auto open=setup("softap_qr",{{"ssid","FF1"}});
  check(ff::overlay_panel(open).qr=="WIFI:T:nopass;S:FF1;;","Open hotspot encoding");
  auto claim=setup("claim_qr",{{"url","https://example.org/claim?a=1&b=2"},{"device_name","My Art Computer"}});
  p.command("overlay.set",claim);auto before=p.overlay();
  const auto claim_panel=ff::overlay_panel(claim);
  check(claim_panel.qr=="https://example.org/claim?a=1&b=2"&&claim_panel.before_qr.size()==2&&
        claim_panel.before_qr[0].markup=="Pair with the Feral File app"&&
        claim_panel.before_qr[1].markup=="Scan this code with your phone's camera or the Feral File app."&&
        claim_panel.after_qr.size()==1&&claim_panel.after_qr[0].markup=="Keep this code private: it can be used to pair with this Art Computer.",
        "Claim copy follows 3.1.0 and must not ask for the same Wi-Fi");

  for(auto bad:{setup("unknown"),setup("softap_qr"),setup("claim_qr",{{"url",12}}),setup("claim_qr",{{"url","javascript:alert(1)"}}),setup("joining",{{"client_attached","yes"}}),setup("joining",{{"extra",true}})}) {
   bool rejected=false;try{p.command("overlay.set",bad);}catch(const ff::Error&){rejected=true;}
   check(rejected&&p.overlay()==before,"Invalid narration must fail without erasing previous QR");
  }
  p.command("overlay.set",setup("ready"));check(p.overlay().is_null(),"Ready must clear setup UI");
  p.command("overlay.set",{{"owner","pairing"},{"state","pairing_code"}});
  p.command("overlay.set",setup("hidden"));check(p.overlay()["owner"]=="pairing","Setup hide cannot erase another owner");
  p.command("overlay.set",setup("ready"));check(p.overlay()["owner"]=="pairing","Setup ready cannot erase another owner");
  wifi["fields"]["reason"]="  Try <again> & wait  ";
  auto join=ff::overlay_panel(wifi);
  check(join.before_qr.size()==2&&join.before_qr[1].markup=="Try &lt;again&gt; &amp; wait","Join reason must appear above the QR, escaped and trimmed");
  check(join.after_qr.size()==1&&join.after_qr.front().markup.find("Wi-Fi Settings → <b>FF1: test;</b>")!=std::string::npos,"Join recovery must emphasize SSID below the QR");
  auto approval=ff::overlay_panel({{"owner","pairing"},{"state","approval"},{"fields",{{"browserName","   "}}}});
  check(approval.before_qr.front().markup=="The browser wants to play art on this Art Computer.","Fallback browser label opens the sentence");
  auto updating=ff::overlay_panel(setup("updating",{{"progress",89.9}}));
  check(updating.before_qr.size()==3&&updating.before_qr[1].markup=="90%"&&updating.before_qr[2].markup=="Don't unplug it.","Percent and power warning each get a subtitle gap");
  // 3.1.0 ExhibitionCard: opacity 900 ms ease, in and out.
  check(ff::title_card_opacity(0,true,0)==0&&ff::title_card_opacity(0,true,900)==1&&ff::title_card_opacity(0,true,60000)==1,"Title card fades in over 900 ms");
  check(std::abs(ff::title_card_opacity(0,true,450)-.8024f)<.001,"Title card uses the CSS ease curve");
  check(ff::title_card_opacity(1,false,0)==1&&ff::title_card_opacity(1,false,900)==0&&
        std::abs(ff::title_card_opacity(1,false,450)-.1976f)<.001,"Title card fades out over 900 ms");
  check(ff::title_card_opacity(.4f,false,0)==.4f&&ff::title_card_opacity(.4f,false,900)==0&&ff::title_card_opacity(.4f,true,900)==1,
        "A card hidden mid-fade leaves from the opacity on screen");
  // 3.1.0 loading cover: only a selected work with no frame to present waits.
  ff::Occurrence work;
  check(ff::loading_cover_delay_ms==2000&&ff::awaiting_frame(work),"A work that has not committed awaits its first frame");
  work.stage="committed";check(ff::awaiting_frame(work),"Navigation alone is not a frame");
  work.frame_available=true;check(!ff::awaiting_frame(work),"A captured frame ends the wait so the normal fade applies");
  work.frame_available=false;work.stage="failed";check(!ff::awaiting_frame(work),"A failed work shows its failure, not the loading cover");
  work.stage="presented";check(!ff::awaiting_frame(work),"A presented work is not loading");
  // The drawn pointer eases toward the input position.
  check(ff::pointer_ease(0,100,0,45)==0,"No time passed, no movement");
  check(std::abs(ff::pointer_ease(0,100,45,45)-63.212)<.001,"One time constant closes 63% of the distance");
  check(std::abs(ff::pointer_ease(ff::pointer_ease(0,100,4,45),100,12,45)-ff::pointer_ease(0,100,16,45))<1e-9,
        "The same elapsed time gives the same position at any frame rate");
  check(ff::pointer_ease(99.6,100,1,45)==100&&ff::pointer_ease(100,100,16,45)==100,"The pointer settles exactly on the input position");
  check(ff::pointer_ease(0,100,16,0)==100,"No time constant means no easing");
  double drawn=0;int frames=0;while(drawn!=36&&frames<100){drawn=ff::pointer_ease(drawn,36,1000./60,ff::pointer_ease_time_ms);++frames;}
  check(frames>=4&&frames<=14,"A 36 pixel batch spreads over the frames to the next batch and settles within a quarter second");

  // feral-file#3635 edge cases for the 1-minute passive Wi-Fi join QR.
  {
   const auto dir2 = std::filesystem::temp_directory_path()/("ff-overlay-3635-"+ff::uuid());
   std::filesystem::create_directories(dir2);
   ff::Store s2((dir2/"state.sqlite").string());
   ff::Playback pb(s2);
   pb.tick(1000, ff::wall_ms());
   pb.command("connectivity.set", {{"online", false}});
   auto passive_qr = setup("softap_qr", {{"ssid", "FF1-new"}, {"passive", true}});
   pb.command("overlay.set", passive_qr);
   pb.tick(70000, ff::wall_ms());
   check(!pb.overlay().is_null(), "Brand-new unit with no saved work keeps the Wi-Fi join QR past 1 minute");
   // A phone attaching during the first minute sends non-passive client_attached.
   ff::Json pl = {{"dpVersion","1.1.0"},{"id","p1"},{"items",{{{"id","i1"},{"source","https://example.org/a.html"}}}}};
   pb.command("playback.replace", {{"playlist", pl}});
   auto id = pb.desired()->id;
   pb.committed(id);
   // Late frame_ready after the 60s window already elapsed clears passive QR immediately.
   const auto rev = pb.revision();
   pb.frame_ready(id);
   check(pb.overlay().is_null() && pb.revision() > rev, "Late frame_ready clears an expired passive Wi-Fi QR immediately");
   // Phone attaching to the hotspot sends non-passive softap_qr and stays visible past 1 minute.
   pb.command("overlay.set", setup("softap_qr", {{"ssid", "FF1-new"}, {"client_attached", true}}));
   pb.tick(200000, ff::wall_ms());
   check(!pb.overlay().is_null(), "Attached phone setup QR never auto-clears");

   // feral-file#3658: offline_cache downloading overlay and ephemeral offlineCapture.set lifecycle.
   auto dl_panel = ff::overlay_panel({{"owner","offline_cache"},{"state","downloading"},{"fields",{{"current",2},{"total",5}}}});
   check(!dl_panel.empty() && dl_panel.before_qr.size() == 3 &&
         dl_panel.before_qr[0].markup == "Downloading for offline display" &&
         dl_panel.before_qr[1].markup == "2 of 5",
         "Offline download overlay renders title and counter");
   pb.command("overlay.set", setup("hidden"));
   pb.command("connectivity.set", {{"online", true}});
   auto cap_res = pb.command("offlineCapture.set", {{"item", {{"source", "https://example.org/cap.html"}}}, {"current", 1}, {"total", 3}});
   check(pb.offline_capture_active() && pb.desired() && pb.desired()->item.at("source") == "https://example.org/cap.html" &&
         !pb.overlay().is_null() && pb.overlay()["owner"] == "offline_cache" && pb.overlay()["fields"]["current"] == 1,
         "offlineCapture.set selects capture item ephemerally under downloading overlay");
   pb.live_observed(cap_res["occurrence"].get<std::string>(), "https://example.org/cap.html",
                    ff::Json::array({{{"url","https://example.org/cap.html"},{"method","GET"},{"status",200}}}),
                    false, "https://example.org/cap.html");
   check(pb.snapshot()["liveObserved"]["occurrence"] == cap_res["occurrence"],
         "liveObserved publishes for offlineCapture occurrence");
   pb.command("offlineCapture.set", {{"stop", true}});
   check(!pb.offline_capture_active() && pb.overlay().is_null() &&
         pb.desired() && pb.desired()->item.at("source") == "https://example.org/a.html",
         "offlineCapture.set stop restores owner playlist without mutating SQLite state");
   // Owner playback command preempts active offlineCapture immediately.
   pb.command("offlineCapture.set", {{"item", {{"source", "https://example.org/cap2.html"}}}, {"current", 2}, {"total", 3}});
   pb.command("playback.select", {{"index", 0}});
   check(!pb.offline_capture_active() && pb.overlay().is_null() &&
         pb.desired() && pb.desired()->item.at("source") == "https://example.org/a.html",
         "Owner playback command preempts active offlineCapture");

   // F1: thermal hold clears offlineCapture state so playback resumes cleanly after cooling.
   pb.command("offlineCapture.set", {{"item", {{"source", "https://example.org/cap-th.html"}}}, {"current", 1}, {"total", 1}});
   pb.command("health.set", {{"thermal", true}});
   check(!pb.offline_capture_active() && pb.overlay().is_null() && !pb.desired(),
         "Thermal hold clears offlineCapture state and overlay");
   pb.command("health.set", {{"thermal", false}});
   check(!pb.offline_capture_active() && pb.overlay().is_null() &&
         pb.desired() && pb.desired()->item.at("source") == "https://example.org/a.html",
         "Clearing thermal hold restores owner artwork without stale download overlay");

   // F2: host-enforced capture lease expires in tick() if controld crashes or restarts.
   pb.command("offlineCapture.set", {{"item", {{"source", "https://example.org/cap-lease.html"}}}, {"current", 1}, {"total", 1}});
   check(pb.offline_capture_active(), "Capture active before lease expiry");
   pb.tick(400000, ff::wall_ms());
   check(!pb.offline_capture_active() && pb.overlay().is_null() &&
         pb.desired() && pb.desired()->item.at("source") == "https://example.org/a.html",
         "Host capture lease expires and restores owner playback");

   // F3: afterOccurrence fences subsequent batch items after an owner preemption.
   auto cap_f3 = pb.command("offlineCapture.set", {{"item", {{"source", "https://example.org/cap-f3a.html"}}}, {"current", 1}, {"total", 2}});
   pb.command("playback.select", {{"index", 0}});
   bool fenced = false;
   try {
     pb.command("offlineCapture.set", {{"item", {{"source", "https://example.org/cap-f3b.html"}}}, {"current", 2}, {"total", 2}, {"afterOccurrence", cap_f3["occurrence"]}});
   } catch (const ff::Error& e) {
     fenced = (e.code == "capture_preempted");
   }
   check(fenced && !pb.offline_capture_active() && pb.desired() && pb.desired()->item.at("source") == "https://example.org/a.html",
         "afterOccurrence rejects subsequent batch item after owner preemption");

   // F4: unchanged playback.sleep {sleeping:false} on an awake device still restores owner artwork.
   pb.command("offlineCapture.set", {{"item", {{"source", "https://example.org/cap-f4.html"}}}, {"current", 1}, {"total", 1}});
   pb.command("playback.sleep", {{"sleeping", false}});
   check(!pb.offline_capture_active() && pb.overlay().is_null() &&
         pb.desired() && pb.desired()->item.at("source") == "https://example.org/a.html",
         "Unchanged wake command preempting capture restores owner artwork instead of leaving capture selected");

   // F6: capture preserves owner autoplay_hold (both held and explicitly released) across stop and lease expiry.
   pb.command("artworkPermissions.set", {{"autoplay", false}});
   check(pb.desired() && pb.desired()->autoplay_hold && pb.media_paused(),
         "autoplay:false holds owner occurrence before capture");
   pb.command("offlineCapture.set", {{"item", {{"source", "https://example.org/cap-f6a.html"}}}, {"current", 1}, {"total", 2}});
   pb.command("offlineCapture.set", {{"item", {{"source", "https://example.org/cap-f6b.html"}}}, {"current", 2}, {"total", 2}});
   pb.command("offlineCapture.set", {{"stop", true}});
   check(!pb.offline_capture_active() && pb.desired() && pb.desired()->autoplay_hold && pb.media_paused(),
         "Stopping offlineCapture restores unreleased owner autoplay hold");
   // Lease expiry also restores unreleased hold.
   pb.command("offlineCapture.set", {{"item", {{"source", "https://example.org/cap-f6c.html"}}}, {"current", 1}, {"total", 1}});
   pb.tick(700000, ff::wall_ms());
   check(!pb.offline_capture_active() && pb.desired() && pb.desired()->autoplay_hold && pb.media_paused(),
         "Capture lease expiry restores unreleased owner autoplay hold");
   // Explicitly releasing the hold before capture must stay released after capture stops.
   pb.command("playback.pause", {{"paused", false}});
   check(pb.desired() && !pb.desired()->autoplay_hold && !pb.media_paused(),
         "playback.pause releases owner autoplay hold");
   pb.command("offlineCapture.set", {{"item", {{"source", "https://example.org/cap-f6d.html"}}}, {"current", 1}, {"total", 1}});
   pb.command("offlineCapture.set", {{"stop", true}});
   check(!pb.offline_capture_active() && pb.desired() && !pb.desired()->autoplay_hold && !pb.media_paused(),
         "Stopping offlineCapture preserves explicitly released owner autoplay hold");

   // F8: invisible setup narration yields to the download overlay while visible setup panels keep priority.
   pb.command("overlay.set", {{"owner", "setup"}, {"state", "connecting"}});
   pb.command("offlineCapture.set", {{"item", {{"source", "https://example.org/cap-f8.html"}}}, {"current", 1}, {"total", 1}});
   check(pb.overlay().is_object() && pb.overlay()["owner"] == "offline_cache" && pb.overlay()["state"] == "downloading" &&
             !pb.setup_active(),
         "Invisible setup narration yields to active offlineCapture download overlay");
   pb.command("overlay.set", {{"owner", "setup"}, {"state", "softap_qr"}, {"fields", {{"ssid", "FF1-TEST"}, {"password", "12345678"}}}});
   check(pb.overlay().is_object() && pb.overlay()["owner"] == "setup" && pb.overlay()["state"] == "softap_qr" &&
             pb.setup_active(),
         "Visible setup panel keeps priority over offlineCapture download overlay");
   pb.command("overlay.set", {{"owner", "setup"}, {"state", "hidden"}});
   pb.command("offlineCapture.set", {{"stop", true}});
   std::filesystem::remove_all(dir2);
  }
  std::filesystem::remove_all(directory);std::cout<<"Native setup panel, QR, ownership, title card fade and loading cover tests passed\n";return 0;
 }catch(const std::exception& e){std::filesystem::remove_all(directory);std::cerr<<e.what()<<'\n';return 1;}
}
