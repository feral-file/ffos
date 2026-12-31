#pragma once
#include <chrono>
#include <optional>

namespace ff {
// Decides when a web work is reopened because its viewport changed size: the
// output rotated, or the margin changed.
//
// The host keeps the last frame it showed, and the browser's buffer under it,
// until a frame of the new size arrives. Chromium does not send that frame
// before it gets the buffer back, so the work stops drawing. Going back to the
// old size does not free it either: every change needs a reopen. Many works
// also lay themselves out only once, when they load.
//
// Waiting for the size to settle makes one reopen of a margin drag.
class ResizeSettle {
 public:
  using Clock = std::chrono::steady_clock;
  static constexpr std::chrono::milliseconds delay{500};
  ResizeSettle(int width, int height) : width_(width), height_(height) {}
  // True when the size differs from the one passed last.
  bool update(int width, int height, Clock::time_point now) {
    if (width == width_ && height == height_) return false;
    width_ = width;
    height_ = height;
    changed_at_ = now;
    return true;
  }
  bool settled(Clock::time_point now) const { return changed_at_ && now - *changed_at_ >= delay; }

 private:
  int width_, height_;
  std::optional<Clock::time_point> changed_at_;
};
}
