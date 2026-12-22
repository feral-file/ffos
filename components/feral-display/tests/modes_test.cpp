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
   ff::Playback q(store);q.tick(1000,1000);q.tick(16000,16000);
   q.command("playback.replace",{{"playlist",playlist}});auto live=q.desired()->id;q.committed(live);q.presented(live);
   q.command("connectivity.set",{{"online",false}});
   check(!q.online()&&q.desired()->id!=live,"A first report of offline re-creates the work");
   ff::Playback r(store);r.tick(1000,1000);r.tick(16000,16000);
   r.command("playback.replace",{{"playlist",playlist}});auto unrouted=r.desired()->id;r.failed(unrouted,"Unavailable");
   r.command("connectivity.set",{{"online",true},{"sources",{{"bundleRoot","/tmp/bundles"}}}});
   check(r.desired()->id!=unrouted&&r.desired()->stage=="loading","A work that failed under the assumption is retried on the first real report");
  }
  {
   // Leaving Repeat off, re-casting, re-selecting, or unpausing a non-looping
   // work held at EOF resumes playback instead of freezing on the last frame.
   ff::Store store((directory/"repeat-hold.sqlite").string());ff::Playback p(store);p.tick(1000,1000);
   std::vector<std::pair<std::string,double>> seeks;bool seekable=true;
   p.set_seek_handler([&](const std::string& id,double seconds){
     if(!seekable)throw ff::Error("unsupported","not seekable");seeks.emplace_back(id,seconds);});
   auto show=[&]{auto id=p.desired()->id;p.committed(id);p.presented(id);return id;};
   ff::Json one_video={{"items",ff::Json::array({
     {{"id","v1"},{"source","https://example.org/v1.mp4"},{"display",{{"loop",false}}}}})}};
   p.command("playback.mode",{{"loop","none"}});
   p.command("playback.replace",{{"playlist",one_video}});
   auto id=show();
   p.ended(id);p.tick(2000,2000);
   check(p.desired()->id==id&&seeks.empty(),"Repeat off holds a finished video on its final frame");
   // Enabling Repeat one rewinds the held occurrence in place.
   auto r=p.command("playback.mode",{{"loop","one"}});
   check(r["outcome"]=="applied"&&p.desired()->id==id&&seeks.size()==1&&seeks.back()==std::pair{id,0.0},
     "Enabling Repeat one after EOF rewinds the held work in place");
   p.ended(id);p.tick(3000,3000);
   check(p.desired()->id==id&&seeks.size()==2&&seeks.back()==std::pair{id,0.0},
     "Subsequent EOF repeats in place under Repeat one");
   // Re-casting or re-selecting while held at EOF restarts from 0 (seek when
   // seekable, reload when unseekable); a still-playing work stays untouched.
   p.command("playback.mode",{{"loop","none"}});
   p.ended(id);p.tick(4000,4000);
   auto before_recast=seeks.size();auto gen=p.generation();
   p.command("playback.replace",{{"playlist",one_video}});
   check(p.desired()->id==id&&p.generation()==gen+1&&seeks.size()==before_recast+1&&seeks.back()==std::pair{id,0.0},
     "Re-casting an ended work rewinds it in place");
   // While playing (not at EOF), re-casting keeps the work without seeking.
   p.command("playback.replace",{{"playlist",one_video}});
   check(p.desired()->id==id&&seeks.size()==before_recast+1,"Re-casting an active work does not seek");
   p.ended(id);p.tick(5000,5000);
   auto sel=p.command("playback.select",{{"index",0}});
   check(sel["outcome"]=="applied"&&p.desired()->id==id&&seeks.size()==before_recast+2&&seeks.back()==std::pair{id,0.0},
     "Re-selecting an ended work rewinds it in place");
   // Unseekable renderer falls back to reloading a fresh occurrence on mode, replace, and select.
   seekable=false;
   p.ended(id);p.tick(6000,6000);
   auto mode_reload=p.command("playback.mode",{{"loop","playlist"}});
   check(mode_reload["outcome"]=="accepted"&&p.desired()->id!=id,"Enabling repeat reloads an unseekable work held at EOF");
   id=show();
   p.command("playback.mode",{{"loop","none"}});
   p.ended(id);p.tick(7000,7000);
   p.command("playback.replace",{{"playlist",one_video}});
   check(p.desired()->id!=id,"Re-casting an unseekable work held at EOF reloads it");
   id=show();
   p.ended(id);p.tick(8000,8000);
   auto sel_reload=p.command("playback.select",{{"index",0}});
   check(sel_reload["outcome"]=="accepted"&&p.desired()->id!=id,"Re-selecting an unseekable work held at EOF reloads it");
   // Multi-item playlist held on its final video restarts that video when
   // switching to Repeat playlist (no immediate jump to slot 0), then advances on next EOF.
   seekable=true;seeks.clear();
   ff::Json two_videos={{"items",ff::Json::array({
     {{"id","a"},{"source","https://example.org/a.mp4"},{"duration",2},{"display",{{"loop",false}}}},
     {{"id","b"},{"source","https://example.org/b.mp4"},{"duration",2},{"display",{{"loop",false}}}}})}};
   p.command("playback.mode",{{"loop","none"}});
   p.command("playback.replace",{{"playlist",two_videos},{"index",1}});
   auto b=show();
   p.ended(b);p.tick(9000,9000);
   // Even after the slot duration elapses while held, enabling Repeat playlist restarts B cleanly.
   p.tick(15000,15000);
   check(p.desired()->id==b&&seeks.empty(),"Elapsed duration under Repeat off keeps final slot held");
   p.command("playback.mode",{{"loop","playlist"}});
   check(p.desired()->id==b&&seeks.size()==1&&seeks.back()==std::pair{b,0.0},
     "Enabling Repeat playlist on final held video restarts it in place without jumping immediately");
   p.tick(16500,16500);
   check(p.desired()->id==b&&seeks.size()==1,"Restarting a held final slot resets its duration clock");
   p.ended(b);p.tick(16600,16600);
   check(p.desired()->index==0,"After restarting under Repeat playlist, the next EOF advances to slot 0");
   // Paused at EOF: enabling repeat waits for unpause, then rewinds cleanly.
   p.command("playback.mode",{{"loop","none"}});
   p.command("playback.replace",{{"playlist",one_video}});
   id=show();seeks.clear();
   p.ended(id);p.tick(17000,17000);
   p.command("playback.pause",{{"paused",true}});
   p.command("playback.mode",{{"loop","one"}});
   check(p.desired()->id==id&&seeks.empty(),"Enabling repeat while paused at EOF does not restart until resumed");
   p.tick(20000,20000);
   p.command("playback.pause",{{"paused",false}});
   check(p.desired()->id==id&&seeks.size()==1&&seeks.back()==std::pair{id,0.0},
     "Unpausing an ended work with repeat enabled rewinds it in place");
   // The same when the pause lands before the queued EOF is processed: Repeat
   // off would have held the final work, so it is the one that plays again.
   for(const bool paused_first:{true,false}){
    p.command("playback.mode",{{"loop","none"}});
    p.command("playback.replace",{{"playlist",two_videos},{"index",1}});
    auto last=show();seeks.clear();
    p.ended(last);
    if(paused_first){p.command("playback.pause",{{"paused",true}});p.tick(20100,20100);}
    p.command("playback.mode",{{"loop","playlist"}});
    if(paused_first){check(seeks.empty(),"A paused work is not restarted before it resumes");p.command("playback.pause",{{"paused",false}});}
    p.tick(20200,20200);
    check(p.desired()->id==last&&seeks.size()==1&&seeks.back()==std::pair{last,0.0},
      "A final work whose EOF is still queued when Repeat is enabled plays again");
   }
   // Works after it that cannot play do not make it any less the last one.
   auto blocked_tail=two_videos;blocked_tail["items"].push_back(blocked_tail["items"][0]);
   blocked_tail["items"][2]["id"]="tail";blocked_tail["items"][2]["source"]="https://example.org/tail.mp4";
   p.command("playback.mode",{{"loop","none"}});
   p.command("playback.replace",{{"playlist",blocked_tail},{"index",1}});
   p.command("brokenSources.set",{{"sources",{"https://example.org/tail.mp4"}}});
   auto middle=show();seeks.clear();
   p.ended(middle);p.command("playback.pause",{{"paused",true}});
   p.command("playback.mode",{{"loop","playlist"}});p.command("playback.pause",{{"paused",false}});
   p.tick(20250,20250);
   check(p.desired()->id==middle&&seeks.size()==1,"The last playable work plays again though broken ones follow it");
   p.command("brokenSources.set",{{"sources",ff::Json::array()}});
   // A queued EOF that Repeat off would not have held still advances, whatever
   // happens around it.
   p.command("playback.mode",{{"loop","none"}});
   p.command("playback.replace",{{"playlist",two_videos},{"index",0}});
   auto earlier=show();seeks.clear();
   p.ended(earlier);p.command("playback.pause",{{"paused",true}});
   p.command("playback.mode",{{"loop","playlist"}});p.command("playback.pause",{{"paused",false}});
   p.tick(20300,20300);
   check(p.desired()->index==1&&seeks.empty(),"A finished work before the last one gives way to the next");
   auto repeating=show();
   p.ended(repeating);p.command("playback.pause",{{"paused",true}});p.command("playback.mode",{{"loop","playlist"}});
   p.command("playback.pause",{{"paused",false}});p.tick(20400,20400);
   check(p.desired()->index==0&&seeks.empty(),"Pausing at the end under Repeat playlist does not replay the work");
   p.command("playback.replace",{{"playlist",one_video}});id=show();
   // Manual media.seek clears the held-EOF flag so enabling repeat does not double-seek.
   p.command("playback.mode",{{"loop","none"}});
   p.ended(id);p.tick(21000,21000);
   seeks.clear();
   p.command("media.seek",{{"occurrence",id},{"seconds",5.0}});
   p.command("playback.mode",{{"loop","one"}});
   check(seeks.size()==1&&seeks[0]==std::pair{id,5.0},"Manual seek clears held EOF so enabling repeat does not seek back to 0");
   // Timer-held final slot (non-EOF looping work) under Repeat off gets a fresh
   // slot when switching to Repeat playlist without reloading the renderer.
   seeks.clear();
   ff::Json two_timed={{"items",ff::Json::array({
     {{"id","g1"},{"source","https://example.org/g1"},{"duration",2}},
     {{"id","g2"},{"source","https://example.org/g2"},{"duration",2}}})}};
   p.command("playback.mode",{{"loop","none"}});
   p.command("playback.replace",{{"playlist",two_timed},{"index",1}});
   auto g2=show();
   p.tick(26000,26000);
   check(p.desired()->id==g2,"Repeat off holds timer-expired final slot");
   p.command("playback.mode",{{"loop","playlist"}});
   check(p.desired()->id==g2&&seeks.empty(),"Leaving Repeat off on a timer-held final slot keeps the running renderer");
   p.tick(27900,27900);check(p.desired()->id==g2,"Leaving Repeat off gives the timer-held final slot a fresh duration");
   p.tick(28000,28000);check(p.desired()->index==0,"Timer-held final slot advances to slot 0 after its fresh duration");
   // The same when Repeat is enabled while paused, however long the pause.
   p.command("playback.mode",{{"loop","none"}});
   p.command("playback.replace",{{"playlist",two_timed},{"index",1}});
   g2=show();p.tick(32000,32000);
   p.command("playback.pause",{{"paused",true}});p.tick(33000,33000);
   p.command("playback.mode",{{"loop","playlist"}});p.tick(40000,40000);
   p.command("playback.pause",{{"paused",false}});
   p.tick(41900,41900);check(p.desired()->id==g2&&seeks.empty(),"A held slot resumed under Repeat gets its full duration");
   p.tick(42000,42000);check(p.desired()->index==0,"It then gives way to the next work");
   // A work paused inside its slot keeps the time it had left.
   p.command("playback.mode",{{"loop","none"}});
   p.command("playback.replace",{{"playlist",two_timed},{"index",1}});
   g2=show();p.tick(43500,43500);
   p.command("playback.pause",{{"paused",true}});p.tick(50000,50000);
   p.command("playback.mode",{{"loop","playlist"}});p.command("playback.pause",{{"paused",false}});
   p.tick(50400,50400);check(p.desired()->id==g2,"A slot paused early is not over");
   p.tick(50500,50500);check(p.desired()->index==0,"It ends after the time it had left");
   // Failure while held at EOF clears held-EOF state so mode changes cannot bypass recovery backoff.
   p.command("playback.mode",{{"loop","none"}});
   p.command("playback.replace",{{"playlist",one_video}});
   auto doomed=show();seeks.clear();
   p.ended(doomed);p.tick(51000,51000);
   p.failed(doomed,"Worker exited");
   auto mode_after_fail=p.command("playback.mode",{{"loop","one"}});
   check(mode_after_fail["outcome"]=="applied"&&p.desired()->id==doomed&&p.desired()->stage=="failed"&&seeks.empty(),
     "Enabling repeat after a held-EOF failure preserves recovery backoff without reselecting");
   p.set_seek_handler(nullptr);
  }
  std::filesystem::remove_all(directory);std::cout<<"Playback mode and shuffle restart tests passed\n";return 0;
 }catch(const std::exception& error){std::filesystem::remove_all(directory);std::cerr<<error.what()<<'\n';return 1;}
}
