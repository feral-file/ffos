#pragma once

#include "ff/surface.hpp"
#include <string_view>

namespace ff {
struct PanelLayout {
  int width, height;
  bool rotated;
};
constexpr PanelLayout panel_layout(int w, int h, bool landscape) {
  return !landscape && w > h ? PanelLayout{h, w, true}
                             : PanelLayout{w, h, false};
}

constexpr int panel_degrees(std::string_view name) {
  return name == "90" ? 90 : name == "180" ? 180 : name == "270" ? 270 : 0;
}
constexpr PanelLayout oriented_panel(int w, int h, int degrees) {
  return (degrees == 90 || degrees == 270) ? PanelLayout{h, w, true}
                                           : PanelLayout{w, h, false};
}
constexpr std::pair<double, double> panel_point(double x, double y, int w,
                                                 int h, int degrees) {
  switch (degrees) {
  case 90: return {h - 1 - y, x};
  case 180: return {w - 1 - x, h - 1 - y};
  case 270: return {y, w - 1 - x};
  default: return {x, y};
  }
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
