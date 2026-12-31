#pragma once
#include <algorithm>
#include <charconv>
#include <chrono>
#include <string_view>
#include <cstdint>
namespace ff {
// A busy renderer can hold the GPU for several seconds during startup.
// Never charge time spent producing pixels to a submitted page flip.
constexpr int64_t writer_timeout_ns = 10'000'000'000LL;
struct PageProgress {
  int64_t queued = 0, accepted = 0;
  bool expired(int64_t now) const {
    return accepted ? now - accepted >= 3'000'000'000LL
                    : now - queued >= writer_timeout_ns;
  }
};

inline int64_t mono_ns() {
  return std::chrono::duration_cast<std::chrono::nanoseconds>(
             std::chrono::steady_clock::now().time_since_epoch())
      .count();
}
struct Raster {
  int64_t pixels = 0, khz = 0;
  int64_t mhz() const { return (khz * 1000000 + pixels / 2) / pixels; }
  int64_t interval(int64_t n = 1) const {
    return (n * pixels * 1000000 + khz / 2) / khz;
  }
  int64_t edge(int64_t phase, int64_t target) const {
    // The event has already retired its predecessor. The nominal timestamp
    // can still be slightly ahead of CLOCK_MONOTONIC at callback entry.
    if (target <= phase)
      return phase + interval();
    auto steps = (target - phase) * khz / (pixels * 1000000);
    return phase + interval(steps + (phase + interval(steps) < target));
  }
};
struct Lead {
  int64_t ns = 6000000;
  void observe(int64_t work, bool missed, int64_t period) {
    int64_t goal = std::clamp<int64_t>(work + 750000, 750000, period - 500000);
    ns = std::min(period - 500000, missed      ? std::max(ns + 1000000, goal)
                                   : goal > ns ? goal
                                               : ns - (ns - goal) / 64);
  }
};
struct Range {
  int low = 0, high = 0;
  bool active = false;
  int64_t span = 0, good = 0, last = 0;
  // EDID vertical limits alone are insufficient. Intersect them with
  // the active link limits reported by the driver to the launcher.
  bool restrict_link(std::string_view link, int64_t mhz) {
    int lo = 0, hi = 0;
    if (link.empty() || low <= 0 || high <= low)
      return false;
    const auto end = link.data() + link.size();
    const auto first = std::from_chars(link.data(), end, lo);
    if (first.ec != std::errc{} || first.ptr == end || *first.ptr != '-')
      return false;
    const auto last = std::from_chars(first.ptr + 1, end, hi);
    if (last.ec != std::errc{} || last.ptr != end || lo <= 0 || hi <= lo)
      return false;
    low = std::max(low, lo);
    high = std::min(high, hi);
    return low < high && mhz > low * 1000LL && mhz <= high * 1000LL + 5;
  }
  void reset() {
    active = false;
    span = good = last = 0;
  }
  void observe(int64_t now) {
    if (!low || !high)
      return;
    auto dt = now - last;
    if (!last || dt <= 0 || dt > 100000000) {
      reset();
      last = now;
      return;
    }
    last = now;
    // Weight elapsed coverage, never the count of short burst frames.
    if (span >= 800000000) {
      span /= 2;
      good /= 2;
    }
    span += dt;
    if (dt >= 1000000000 / high - 500000 && dt <= 1000000000 / low + 500000)
      good += dt;
    if (span >= 400000000 && good * 100 >= span * 72)
      active = true;
    if (good * 100 < span * 48)
      active = false;
  }
  bool eligible(int64_t now) const { return active && now - last < 100000000; }
};
inline int64_t map_target(int64_t raw, int64_t before, int64_t clock,
                          int64_t after) {
  if (!raw || after < before || after - before > 2000000 ||
      raw < clock - 500000000 || raw > clock + 500000000)
    return 0;
  return before + (after - before) / 2 + (raw - clock);
}
} // namespace ff
