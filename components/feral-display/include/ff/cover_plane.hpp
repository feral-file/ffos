#pragma once

#include "ff/artwork_fade.hpp"
#include <algorithm>
#include <cmath>
#include <cstdint>
#include <span>
#include <string_view>

namespace ff {
struct LoadingBar {
  int start, end;
};
inline LoadingBar loading_bar(int width, uint64_t elapsed_ms) {
  const double t = (elapsed_ms % 3000) / 3000.;
  const double phase = t < .66 ? t / .66 : (t - .66) / .34;
  const int left = int(width * (-.6 + 1.6 * artwork_ease(phase)));
  return {std::max(0, left), std::min(width, left + int(.6 * width))};
}

// The only input pixels here are the host's own premultiplied UI. The
// artwork stays on the primary plane, with its original producer lease.
inline uint8_t cover_channel(uint8_t art, uint8_t ui, uint8_t alpha, uint16_t plane) {
  // Same premultiplied source-over as the hardware overlay, for captures.
  constexpr uint64_t full = 65535 * 255;
  const uint64_t sum = uint64_t(ui) * plane * 255 + art * (full - uint64_t(alpha) * plane);
  return std::min<uint64_t>(255, (sum + full / 2) / full);
}

struct CoverPlane {
  enum Kind { Title, Loading, Fade } kind;
  std::span<const uint8_t> rgba;
  int width = 0, height = 0;
  float opacity = 1;
  LoadingBar bar{};
  float red = 0, green = 0, blue = 0;
  std::string_view title_key{};
  float art_opacity = 1;

  bool paint(std::span<uint32_t> out, int w, int h, int pitch,
             bool was_loading) const {
    if (w <= 0 || h <= 0 || pitch < w || out.size() / pitch < size_t(h) ||
        !(opacity >= 0 && opacity <= 1 && art_opacity >= 0 && art_opacity <= 1))
      return false;
    if (kind == Fade) {
      // B*(1-opacity_art) + art*opacity_art on an opaque primary.
      const auto channel = [&](float c) { return uint32_t(std::lround(c * opacity * 255)); };
      const auto color = channel(1) << 24 | channel(red) << 16 |
                         channel(green) << 8 | channel(blue);
      for (int y = 0; y < h; ++y)
        std::fill_n(out.data() + size_t(y) * pitch, w, color);
      return true;
    }
    if (width <= 0 || height <= 0 || width > w || height > h ||
        rgba.size() != size_t(width) * height * 4)
      return false;
    if (kind == Loading) {
      if (height < 4 || bar.start < 0 || bar.end > width || bar.start > bar.end)
        return false;
      // Repaint the label including the previous bar, keeping the black
      // surround when this particular buffer already held a loader.
      if (!was_loading)
        for (int y = 0; y < h; ++y)
          std::fill_n(out.data() + size_t(y) * pitch, w, 0xff000000u);
    } else if (width != w || height != h) {
      return false;
    }
    // Fade-through-background can still be running when the opaque
    // title starts to disappear. Collapse the two source-over operations:
    // title*T + background*(1-A)*(1-T) + artwork*A*(1-T).
    if (kind == Title && art_opacity < 1 && opacity < 1) {
      const float background = (1 - art_opacity) * (1 - opacity);
      const uint32_t alpha = std::lround((opacity + background) * 255);
      const auto channel = [&](uint8_t c, float bg) {
        return uint32_t(std::lround(c * opacity + bg * background * 255));
      };
      const uint32_t blank = alpha << 24 | channel(0, red) << 16 |
                             channel(0, green) << 8 | channel(0, blue);
      for (int y = 0; y < h; ++y) {
        auto dst = out.data() + size_t(y) * pitch;
        auto src = rgba.data() + size_t(y) * w * 4;
        for (int x = 0; x < w; ++x, src += 4) {
          if (src[3] != 255)
            return false;
          dst[x] = !(src[0] | src[1] | src[2]) ? blank :
              alpha << 24 | channel(src[0], red) << 16 |
              channel(src[1], green) << 8 | channel(src[2], blue);
        }
      }
      return true;
    }
    const unsigned scale = std::lround(opacity * 65536);
    const auto mul = [scale](unsigned n) { return (n * scale + 32768) >> 16; };
    for (int y = 0; y < height; ++y) {
      auto dst = out.data() + size_t(y + (h - height) / 2) * pitch + (w - width) / 2;
      auto src = rgba.data() + size_t(y) * width * 4;
      for (int x = 0; x < width; ++x, src += 4) {
        const unsigned alpha = kind == Loading ? 255 : mul(src[3]);
        dst[x] = alpha << 24 | mul(src[0]) << 16 | mul(src[1]) << 8 | mul(src[2]);
      }
      if (kind == Loading && y >= height - 4)
        std::fill(dst + bar.start, dst + bar.end, 0xffa0a0a0u);
    }
    return true;
  }
};
} // namespace ff
