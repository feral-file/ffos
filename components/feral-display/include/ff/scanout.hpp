#pragma once

#include "ff/surface.hpp"

namespace ff {
struct PanelLayout {
  int width, height;
  bool rotated;
};
constexpr PanelLayout panel_layout(int w, int h, bool landscape) {
  return !landscape && w > h ? PanelLayout{h, w, true}
                             : PanelLayout{w, h, false};
}

// Scene traversal owns clipping and subsurfaces. The host can still require
// composition for authored margins, blends, loading covers or transitions.
inline bool native_scanout(const Surface &surface, int width, int height) {
  auto &d = surface.dma;
  return surface.opaque && surface.producer_buffer && d.width == width &&
         d.height == height && d.visible.width == 0 && d.visible.height == 0 &&
         d.count == 1 && d.planes[0].fd >= 0 &&
         d.planes[0].stride >= 4u * unsigned(width) &&
         d.planes[0].offset <= UINT32_MAX;
}
} // namespace ff
