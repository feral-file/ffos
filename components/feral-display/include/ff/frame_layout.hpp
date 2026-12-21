#pragma once
#include "ff/display.hpp"
#include "ff/json.hpp"
#include <chrono>
#include <cstdint>
#include <mutex>
#include <optional>
#include <string>
#include <vector>

namespace ff {
// What the last submitted frame showed, in output pixels with the origin at
// the top left. controld reads it (presentation.layout) to judge a compositor
// capture of the wall: only the host knows whether the artwork was drawn
// alone or under a card, a panel, the loading cover or a crossfade.
struct FrameLayout {
  int width = 0, height = 0;
  std::string occurrence;
  // The artwork's stage rectangle when an artwork surface was drawn.
  std::optional<Bounds> artwork;
  // True only when the presented work was drawn at full opacity, at rest,
  // with nothing drawn over it but the masks.
  bool clean = false;
  // Device UI drawn over part of the artwork without owning the screen: the
  // pointer and the bottom notice band.
  std::vector<Bounds> masks;

  bool operator==(const FrameLayout& other) const {
    const auto same = [](const Bounds& a, const Bounds& b) {
      return a.x == b.x && a.y == b.y && a.width == b.width && a.height == b.height;
    };
    if (width != other.width || height != other.height || occurrence != other.occurrence ||
        clean != other.clean || artwork.has_value() != other.artwork.has_value() ||
        (artwork && !same(*artwork, *other.artwork)) || masks.size() != other.masks.size())
      return false;
    for (size_t i = 0; i < masks.size(); ++i)
      if (!same(masks[i], other.masks[i])) return false;
    return true;
  }
};

inline Json bounds_json(const Bounds& b) {
  return {{"x", b.x}, {"y", b.y}, {"width", b.width}, {"height", b.height}};
}

// The layout of the last submitted frame, shared between the frame loop (which
// publishes it after each swap) and the socket, which SwapControl may serve
// from its own thread while a swap is in progress. The revision advances only
// when the layout changes, so a reader can tell that two reads bracket an
// unchanged screen; ageMs says how long the current layout has been shown.
class LayoutRecord {
 public:
  using Clock = std::chrono::steady_clock;
  void publish(const FrameLayout& layout, Clock::time_point now) {
    std::lock_guard lock(mutex_);
    if (revision_ != 0 && layout == layout_) return;
    layout_ = layout;
    changed_ = now;
    ++revision_;
  }
  Json read(Clock::time_point now) const {
    std::lock_guard lock(mutex_);
    Json masks = Json::array();
    for (const auto& m : layout_.masks) masks.push_back(bounds_json(m));
    const auto age = revision_ == 0 ? 0
        : std::chrono::duration_cast<std::chrono::milliseconds>(now - changed_).count();
    return {{"revision", revision_},
            {"ageMs", age},
            {"width", layout_.width},
            {"height", layout_.height},
            {"occurrence", layout_.occurrence.empty() ? Json(nullptr) : Json(layout_.occurrence)},
            {"artwork", layout_.artwork ? bounds_json(*layout_.artwork) : Json(nullptr)},
            {"clean", revision_ != 0 && layout_.clean},
            {"masks", masks}};
  }

 private:
  mutable std::mutex mutex_;
  FrameLayout layout_;
  Clock::time_point changed_{};
  uint64_t revision_ = 0;
};
}  // namespace ff
