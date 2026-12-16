#include "ff/playback.hpp"
#include <algorithm>
#include <filesystem>
#include <iostream>
#include <set>

namespace {void check(bool value,const char* reason){if(!value)throw std::runtime_error(reason);}}
int main(){
 auto directory=std::filesystem::temp_directory_path()/("ff-modes-"+ff::uuid());std::filesystem::create_directory(directory);
 try {
  ff::Json playlist={{"items",ff::Json::array()}};
  for(int i=0;i<12;++i)playlist["items"].push_back({{"id",std::to_string(i)},{"source","https://example.org/same"},{"duration",1}});
  std::vector<int> retained;
  {
   ff::Store store((directory/"state.sqlite").string());ff::Playback p(store);p.tick(1000,1000);
   p.command("playback.replace",{{"playlist",playlist},{"index",6}});auto current=p.desired()->id;
   p.committed(current);p.presented(current);
   p.command("playback.mode",{{"loop","none"},{"shuffle",true}});
   retained=p.state()["order"].get<std::vector<int>>();
   check(retained.front()==6&&p.desired()->id==current,"Shuffle anchors current slot without remount");
   auto sorted=retained;std::sort(sorted.begin(),sorted.end());
   for(int i=0;i<12;++i)check(sorted[i]==i,"Shuffle keeps every equal-URL slot once");
  }
  {
   ff::Store store((directory/"state.sqlite").string());ff::Playback p(store);p.tick(1000,1000);
   check(p.state()["order"]==retained&&p.state()["shuffle"]==true,"Restart restores exact shuffle order");
   auto current=p.desired()->id;p.committed(current);p.presented(current);
   std::set<int> seen{p.desired()->index};
   for(int i=1;i<12;++i){
    p.tick(1000+i*1100,1000+i*1100);check(p.desired()->id!=current,"Finite shuffle must reach next slot");
    current=p.desired()->id;p.committed(current);p.presented(current);seen.insert(p.desired()->index);
   }
   check(seen.size()==12,"Finite shuffle must visit every slot before stopping");
   p.tick(15000,15000);check(p.desired()->id==current,"Loop none holds final shuffled slot");
   p.command("playback.mode",{{"shuffle",false}});
   check(p.desired()->id==current,"Disabling shuffle keeps current occurrence");
   auto original=p.state()["order"].get<std::vector<int>>();for(int i=0;i<12;++i)check(original[i]==i,"Disabling shuffle restores document order");
   p.command("playback.mode",{{"shuffle",true},{"loop","one"}});
   p.command("playback.replace",{{"playlist",playlist}});
   check(p.state()["shuffle"]==false&&p.state()["loop"]=="one","New cast resets shuffle and keeps the device Repeat setting");
  }
  {
   // Duration resolves item, then override, then playlist default.
   ff::Store store((directory/"duration.sqlite").string());ff::Playback p(store);p.tick(1000,1000);
   ff::Json timed={{"defaults",{{"duration",2}}},{"items",ff::Json::array({
     {{"id","default"},{"source","https://example.org/a"}},
     {{"id","override"},{"source","https://example.org/b"},{"override",{{"duration",4}}}},
     {{"id","own"},{"source","https://example.org/c"},{"duration",1},{"override",{{"duration",9}}}}})}};
   p.command("playback.replace",{{"playlist",timed}});
   auto show=[&]{auto id=p.desired()->id;p.committed(id);p.presented(id);return id;};
   show();
   p.tick(2900,2900);check(p.desired()->index==0,"Playlist default duration holds its slot until due");
   p.tick(3000,3000);check(p.desired()->index==1,"Playlist default duration advances an item without its own");
   show();p.tick(6900,6900);check(p.desired()->index==1,"Override duration outranks the playlist default");
   p.tick(7000,7000);check(p.desired()->index==2,"Override duration advances");
   show();p.tick(8000,8000);check(p.desired()->index==0,"Item duration outranks its override");
   // A timer landing on the work already on screen keeps its renderer.
   show();p.command("playback.mode",{{"loop","one"}});
   auto repeated=p.desired()->id;
   p.tick(10000,10000);check(p.desired()->id==repeated,"Repeat one must not reload the work at the end of a slot");
   p.tick(11900,11900);check(p.desired()->id==repeated,"A repeated slot runs its full duration again");
   p.command("playback.mode",{{"loop","playlist"}});
   p.tick(12000,12000);check(p.desired()->index==1,"The repeated slot clock restarted at the repeat, not at first presentation");
   ff::Json single={{"items",ff::Json::array({{{"id","only"},{"source","https://example.org/v"},{"duration",1},{"display",{{"loop",false}}}}})}};
   p.command("playback.replace",{{"playlist",single}});
   auto only=show();
   p.tick(13500,13500);check(p.desired()->id==only,"A single work must not reload at the end of a slot");
   p.ended(only);p.tick(13600,13600);check(p.desired()->id!=only,"A source that ended is reloaded when no renderer can seek");
   {
     // A renderer that can seek is rewound in place: no new occurrence.
     auto rewound=show();std::vector<std::pair<std::string,double>> seeks;bool seekable=true;
     p.set_seek_handler([&](const std::string& id,double seconds){
       if(!seekable)throw ff::Error("unsupported","not seekable");seeks.emplace_back(id,seconds);});
     p.ended(rewound);p.tick(13700,13700);
     check(p.desired()->id==rewound&&p.visible()->id==rewound,"A short clip that ended is rewound, not reloaded");
     check(seeks.size()==1&&seeks[0].first==rewound&&seeks[0].second==0,"The rewind seeks the kept renderer to the start");
     p.tick(14600,14600);check(p.desired()->id==rewound,"The rewind restarts the slot clock");
     seekable=false;p.ended(rewound);p.tick(14700,14700);
     check(p.desired()->id!=rewound,"A renderer that cannot seek is reloaded");
     p.set_seek_handler(nullptr);
   }   // Re-sending the playlist, or jumping to the work on screen, keeps the renderer.
   auto kept=show();auto generation=p.generation();
   single["title"]="Sent again";
   p.command("playback.replace",{{"playlist",single}});
   check(p.desired()->id==kept&&p.visible()->id==kept,"Re-sending the work on screen must not reload it");
   check(p.generation()==generation+1&&p.desired()->generation==p.generation()&&p.desired()->playlist_title=="Sent again",
     "The kept work belongs to the new cast and its document");
   p.command("playback.select",{{"index",0}});
   check(p.desired()->id==kept,"Jumping to the work on screen must not reload it");
   auto restyled=single;restyled["items"][0]["display"]["loop"]=true;
   p.command("playback.replace",{{"playlist",restyled}});
   check(p.desired()->id!=kept,"A changed item is a different work and loads fresh");
   auto loading=p.desired()->id;
   p.command("playback.replace",{{"playlist",restyled}});
   check(p.desired()->id!=loading,"A work that is not on screen yet is not kept");   check(p.snapshot()["order"]==p.state()["order"],"Snapshots carry the play order");
   // A load that keeps receiving bytes outlives the idle limit, up to five minutes.
   auto slow=p.desired()->id;int64_t t=20000;
   for(;t<20000+240000;t+=50000){p.progress(slow);p.tick(t,t);}
   check(p.desired()->id==slow&&p.desired()->stage=="loading","A work still receiving bytes is not failed at 60 seconds");
   p.tick(t+61000,t+61000);check(p.desired()->stage=="failed","A work with no progress for 60 seconds fails");
   p.command("playback.refresh",ff::Json::object());slow=p.desired()->id;auto began=t+61000;
   for(t=began;t<=began+330000;t+=30000){p.progress(slow);p.tick(t,t);}
   check(p.desired()->stage=="failed","Progress never extends a load past five minutes");
   // A stopped playlist does not block the idle default.
   p.command("playback.stop",ff::Json::object());auto stopped=p.generation();
   ff::Json fallback={{"items",ff::Json::array({{{"id","default"},{"source","https://example.org/default"}}})}};
   p.command("playback.replace",{{"playlist",fallback},{"onlyIfNoPlaylist",true}});
   check(p.generation()==stopped+1&&p.desired()&&p.desired()->item["id"]=="default","The idle default replaces a stopped playlist");
   p.command("playback.replace",{{"playlist",single},{"onlyIfNoPlaylist",true}});
   check(p.desired()->item["id"]=="default","The idle default never replaces a playing playlist");
  }
  {
   // Time spent paused before a kept work's slot restarts is not added to the new slot.
   ff::Store store((directory/"paused.sqlite").string());ff::Playback p(store);p.tick(1000,1000);
   ff::Json two={{"items",ff::Json::array({{{"id","x"},{"source","https://example.org/x"},{"duration",10}},{{"id","y"},{"source","https://example.org/y"},{"duration",10}}})}};
   p.command("playback.replace",{{"playlist",two}});auto kept=p.desired()->id;p.committed(kept);p.presented(kept);
   p.command("playback.pause",{{"paused",true}});p.tick(3601000,3601000);
   p.command("playback.replace",{{"playlist",two}});
   check(p.desired()->id==kept&&p.state()["paused"]==false,"Re-sending while paused keeps the work and resumes");
   p.tick(3610000,3610000);check(p.desired()->id==kept,"The restarted slot runs its full duration");
   p.tick(3611001,3611001);check(p.desired()->id!=kept,"A long pause does not stretch the restarted slot");
   auto next=p.desired()->id;p.committed(next);p.presented(next);
   p.command("playback.pause",{{"paused",true}});p.tick(4211001,4211001);
   p.command("playback.select",{{"index",1}});check(p.desired()->id==next,"Selecting the work on screen keeps it");
   p.tick(4212001,4212001);p.command("playback.pause",{{"paused",false}});
   p.tick(4221000,4221000);check(p.desired()->id==next,"The slot restarts at the selection");
   p.tick(4222002,4222002);check(p.desired()->id!=next,"Pause time before the selection is not counted twice");
  }
  {
   // A controller that never reports connectivity must not leave the wall black.
   ff::Store store((directory/"silent.sqlite").string());ff::Playback p(store);p.tick(1000,1000);
   p.tick(15999,15999);check(!p.connectivity_known(),"Connectivity is awaited for the first 15 seconds");
   p.tick(16000,16000);check(p.connectivity_known()&&p.online(),"A silent controller is treated as online");
   p.command("playback.replace",{{"playlist",playlist}});auto shown=p.desired()->id;
   p.committed(shown);p.presented(shown);
   p.command("connectivity.set",{{"online",true},{"sources",{{"bundleRoot","/tmp/bundles"}}}});
   check(p.online()&&p.desired()->id==shown,"The first real report keeps a healthy work");
   p.command("connectivity.set",{{"online",true},{"sources",{{"bundleRoot","/tmp/other"}}}});
   check(p.desired()->id!=shown,"A later source change still reloads");
   // The ordered gateway list is part of the sources (feral-file#3661).
   const ff::Json gateways={"https://ipfs.feralfile.com","https://ipfs.filebase.io"};
   p.command("connectivity.set",{{"online",true},{"sources",{{"bundleRoot","/tmp/other"},{"gatewayHosts",{"ipfs.io"}},{"gateways",gateways}}}});
   check(p.artwork_sources().at("gateways")==gateways,"The gateway list is kept in order");
   for(const ff::Json bad:{ff::Json("https://ipfs.feralfile.com"),ff::Json::array({1}),ff::Json(std::vector<std::string>(17,"https://gw.example"))}){
     bool refused=false;
     try{p.command("connectivity.set",{{"online",true},{"sources",{{"bundleRoot","/tmp/other"},{"gateways",bad}}}});}catch(const std::exception&){refused=true;}
     check(refused,"A malformed gateway list is refused");
   }
   check(p.artwork_sources().at("gateways")==gateways,"A refused report keeps the last sources");
   ff::Playback q(store);q.tick(1000,1000);q.tick(16000,16000);
   q.command("playback.replace",{{"playlist",playlist}});auto live=q.desired()->id;q.committed(live);q.presented(live);
   q.command("connectivity.set",{{"online",false}});
   check(!q.online()&&q.desired()->id!=live,"A first report of offline re-creates the work");
   ff::Playback r(store);r.tick(1000,1000);r.tick(16000,16000);
   r.command("playback.replace",{{"playlist",playlist}});auto unrouted=r.desired()->id;r.failed(unrouted,"Unavailable");
   r.command("connectivity.set",{{"online",true},{"sources",{{"bundleRoot","/tmp/bundles"}}}});
   check(r.desired()->id!=unrouted&&r.desired()->stage=="loading","A work that failed under the assumption is retried on the first real report");
  }
  std::filesystem::remove_all(directory);std::cout<<"Playback mode and shuffle restart tests passed\n";return 0;
 }catch(const std::exception& error){std::filesystem::remove_all(directory);std::cerr<<error.what()<<'\n';return 1;}
}
