#pragma once
#include "ff/display.hpp"
#include <array>
#include <cstdint>

namespace ff {
// The eased bounds are time dependent. Cache only their target.
struct StagePlan {
  Json display;
  int width=0,height=0;
  Bounds target{};
  unsigned rgb=0;
  uint64_t hits=0;
  bool valid=false;
  void update(const Json& next,int w,int h,bool cache=true) {
    if(cache && valid && width==w && height==h && display==next){++hits;return;}
    auto color=display_color(next.value("background","#000000"));
    auto bounds=display_bounds(next,w,h);
    valid=false;
    if(cache) display=next;
    width=w;height=h;target=bounds;
    rgb=std::stoul(color.substr(1),nullptr,16);
    valid=cache;
  }
};

// Use completed presentation timestamps for clock demand. A late CPU
// submission must not by itself cause the hardware profile to oscillate.
struct DemandWindow {
  std::array<uint64_t,12> history{};
  size_t index=0;
  uint64_t last=0;


  bool observe(uint64_t timestamp,uint32_t refresh,bool eligible){
    if(!eligible || !timestamp || refresh<16666000 || refresh>16667500){
      *this={};
      return false;
    }
    // A duplicate is not evidence of another presentation. Reject bursts
    // that average 12 FPS but still need the GPU for back-to-back frames.
    if(last && (timestamp<=last || timestamp-last<4ULL*refresh-refresh/2 ||
                timestamp-last>6ULL*refresh+refresh/2)){
      *this={};
      return false;
    }
    const auto previous=history[index];
    history[index]=last=timestamp;
    index=(index+1)%history.size();
    // Allow two refreshes of jitter over twelve presentations.
    const auto elapsed=timestamp-previous;
    return previous && elapsed>=58ULL*refresh && elapsed<=62ULL*refresh;
  }
};
}
