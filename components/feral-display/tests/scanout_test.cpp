#include "ff/browser_reservation.hpp"
#include "ff/cover_plane.hpp"
#include "ff/output_timing.hpp"
#include "ff/retire_order.h"
#include "ff/scanout.hpp"
#include "ff/scanout_sync.hpp"
#include <cassert>
#include <deque>
#include <vector>

static void cover_pixels() {
  using ff::CoverPlane;
  assert(ff::cover_channel(128, 20, 255, 0) == 128);
  assert(ff::cover_channel(128, 20, 255, 65535) == 20);
  assert(ff::cover_channel(128, 20, 255, 32768) == 74);
  assert(ff::cover_channel(128, 20, 128, 65535) == 84);
  // Preserve origin, channel order, premultiplication and scanline padding.
  const uint8_t pixels[]{255,0,0,255, 0,128,0,128, 0,0,255,255, 0,0,0,0};
  CoverPlane title{CoverPlane::Title, pixels, 2, 2, .5f};
  uint32_t out[6]{0, 0, 42, 0, 0, 43};
  assert(title.paint(out, 2, 2, 3, false));
  assert(out[0] == 0x80800000 && out[1] == 0x40004000 && out[2] == 42);
  assert(out[3] == 0x80000080 && !out[4] && out[5] == 43);
  assert(!title.paint(out, 2, 2, 1, false));
  assert(!title.paint(out, 2, 2, 4, false));
  assert(!title.paint(out, 1, 2, 3, false));
  const uint8_t white[]{255, 255, 255, 255};
  CoverPlane combined{CoverPlane::Title, white, 1, 1, .5f};
  combined.art_opacity = .5f;
  combined.blue = 1;
  assert(combined.paint(out, 1, 1, 1, false));
  assert(out[0] == 0xbf8080bf);
  assert(ff::cover_channel(255, 128, 191, 65535) == 192);
  combined.art_opacity = 0;
  assert(combined.paint(out, 1, 1, 1, false) && out[0] == 0xff8080ff);
  title.art_opacity = .25f;
  assert(!title.paint(out, 2, 2, 3, false)); // title must be opaque
  CoverPlane fade{CoverPlane::Fade, {}, 0, 0, .5f, {}, 1, 0, .5f};
  assert(fade.paint(out, 2, 2, 3, false));
  assert(out[0] == 0x80800040 && out[4] == out[0] && out[5] == 43);

  std::vector<uint8_t> label(4 * 2 * 5);
  label[0] = label[3] = 100;
  CoverPlane loader{CoverPlane::Loading, label, 2, 5, 1, {0, 1}};
  uint32_t screen[4 * 7]{};
  assert(loader.paint(screen, 4, 7, 4, false));
  assert(screen[0] == 0xff000000 && screen[5] == 0xff640000);
  assert(screen[9] == 0xffa0a0a0 && screen[21] == screen[9]);
  loader.bar = {1, 2};
  assert(loader.paint(screen, 4, 7, 4, true));
  assert(screen[9] == 0xff000000 && screen[10] == 0xffa0a0a0);
  loader.bar.end = 3;
  assert(!loader.paint(screen, 4, 7, 4, true));
}

static void scanout_lease() {
  int released = 0;
  ff::Surface s;
  s.dma.width = 2160;
  s.dma.height = 3840;
  s.dma.count = 1;
  s.dma.planes[0] = {4, 8704, 0};
  auto eligible = [&] { return ff::native_scanout(s, 2160, 3840); };
  assert(!eligible());
  s.opaque = true;
  assert(!eligible());
  s.producer_buffer =
      std::shared_ptr<void>(&released, [&](void *) { ++released; });
  assert(eligible());
  assert(!ff::native_scanout(s, 3840, 2160));
  s.dma.visible.width = 2159;
  assert(!eligible());
  s.dma.visible.width = 0;
  s.dma.planes[0].stride = 8000;
  assert(!eligible());
  s.dma.planes[0].stride = 8704;
  s.dma.count = 2;
  assert(!eligible());
  s.dma.count = 1;
  s.opaque = false;
  assert(!eligible());
  auto held = s.producer_buffer;
  s = {};
  assert(!released);
  held.reset();
  assert(released == 1);
}

static void cadence() {
  ff::Range panel{30, 75};
  assert(!panel.restrict_link("", 60000));
  assert(!panel.restrict_link("0-0", 60000));
  assert(!panel.restrict_link("40-60x", 60000));
  assert(!panel.restrict_link("40-60", 30000));
  assert(panel.restrict_link("40-60", 59940));
  assert(panel.low == 40 && panel.high == 60);
  assert(!panel.restrict_link("40-60", 120000));
  ff::Raster native{4400 * 2250, 594000};
  assert(native.mhz() == 60000 && native.edge(0, 41666667) == 50000000);
  for (auto rate : {23976, 29970, 30000, 59940, 60000, 120000}) {
    ff::Raster r{1000000, rate};
    assert(r.mhz() == rate);
    assert(r.edge(0, r.interval(1000)) == r.interval(1000));
  }
  for (auto cadence : {std::vector<int>{320, 17}, std::vector<int>{83, 17, 17},
                       std::vector<int>{21}}) {
    ff::Range r{40, 60};
    int64_t t = 1000000000;
    for (int i = 0; i < 100; i++) {
      r.observe(t += cadence[i % cadence.size()] * 1000000);
      if (cadence.size() > 1)
        assert(!r.active);
    }
    assert(r.active == (cadence.size() == 1));
    assert(!r.eligible(t + 200000000));
    for (int i = 0; i < 30; i++)
      r.observe(t += 33000000);
    assert(!r.active);
  }
  assert(ff::map_target(0, 1, 2, 3) == 0);
  assert(ff::map_target(10000000000, 100, 9999999990, 120) == 120);
  assert(!ff::map_target(10000000, 100, 9999999990, 120));
}

static void media_deadlines() {
  const ff::Raster thirty{4400 * 2250, 297000};
  constexpr int64_t retired = 12822332987000;
  assert(thirty.edge(retired, retired) == retired + thirty.interval());
  assert(thirty.edge(retired, 12822332224894) == retired + thirty.interval());
  // Compare with an absolute clock several hours into playback. Rounding
  // every period separately loses phase at fractional refresh rates.
  for (auto raster :
       {ff::Raster{4400 * 2250, 296703}, ff::Raster{4400 * 2250, 593407},
        ff::Raster{4400 * 2250, 594000}, ff::Raster{4400 * 2250, 1188000}}) {
    auto phase = 10000000000000LL;
    for (int n = 1; n < 10000; n++) {
      auto desired = phase + raster.interval(n);
      assert(raster.edge(phase, desired) == desired);
      assert(raster.edge(phase, desired - 1) == desired);
      assert(raster.edge(phase, desired + 1) == phase + raster.interval(n + 1));
    }
  }
  ff::Lead lead;
  lead.observe(2000000, true, 16666667);
  assert(lead.ns > 6000000);
  auto peak = lead.ns;
  lead.observe(1000000, false, 16666667);
  assert(lead.ns < peak && lead.ns > 6000000);
  lead.observe(64000000, true, 16666667);
  assert(lead.ns < 16666667);
  assert(!ff::map_target(1, 2000000, 1, 1999999));
  assert(!ff::map_target(1, 0, 1, 3000000));
}

// Closed loop: captures share two credits with an immutable pending flip.
// A hardware receipt returns one credit. No callback manufactures a flip.
static void browser_events(std::vector<int64_t> gaps, bool overload) {
  constexpr int64_t tick = 16667;
  ff::BrowserReservation policy;
  std::deque<std::pair<int, int64_t>> waiting;
  int produced = 0, pending = 0, last = 0, shown = 0, dropped = 0;
  int64_t due = 1;
  for (int64_t now = 1; now < tick * 2000; now += tick) {
    if (pending) {
      assert(pending > last);
      last = pending;
      pending = 0;
      ++shown;
    }
    while (produced < 120 && waiting.size() < 2 && due <= now) {
      policy.observe(due, tick);
      waiting.emplace_back(produced + 1, due);
      due += gaps[produced++ % gaps.size()];
    }
    if (waiting.size() == 2 &&
        policy.replace(shown > 0, true, waiting.front().second, now, tick)) {
      ++dropped;
      waiting.pop_front();
    }
    if (!waiting.empty()) {
      pending = waiting.front().first;
      waiting.pop_front();
    }
    assert(waiting.size() + bool(pending) <= 2);
  }
  assert(shown + dropped == 120 && last == 120);
  assert((dropped > 0) == overload);
}
static void reservations() {
  constexpr int64_t tick = 16667;
  for (auto gaps :
       {std::vector<int>{4, 1, 1}, {20, 1}, {2, 0}, {1, 1, 2, 1, 1, 2, 1}}) {
    ff::BrowserReservation r;
    int64_t t = 1;
    for (int i = 0; i < 120; ++i) {
      t += tick * gaps[i % gaps.size()];
      r.observe(t, tick);
      assert(!r.replace(true, true, t, t + tick, tick));
      assert(r.replace(true, true, t, t + 2 * tick, tick));
    }
  }
  ff::BrowserReservation natural;
  for (int i = 1; i <= 470; ++i) {
    int64_t now = i * 1000000LL / 47;
    natural.observe(now, tick);
    assert(!natural.replace(true, true, now, now + tick, tick));
  }
  ff::BrowserReservation r;
  for (int i = 1; i <= 100; ++i)
    r.observe(i * tick / 2, tick);
  assert(r.replace(true, true, 50 * tick, 50 * tick, tick));
  assert(!r.replace(false, true, 0, 50 * tick, tick));
  assert(!r.replace(true, false, 0, 50 * tick, tick));
  assert(!r.replace(true, true, 80 * tick, 80 * tick, tick));
  r.input_until = 90 * tick;
  assert(r.replace(true, true, 80 * tick, 80 * tick, tick));
}
static void repeated_discard() {
  ff_order q{};
  ff_point front{}, discarded[100]{}, replacement{};
  ff_append(&q, &front);
  for (unsigned i = 0; i < 100; ++i) {
    discarded[i].value = i + 1;
    ff_append(&q, &discarded[i]);
    discarded[i].retired = true;
    assert(!ff_pop_retired(&q));
    assert(ff_take_covered(&q) == (i ? &discarded[i - 1] : nullptr));
    assert(q.count == 2 && q.first == &front && q.last == &discarded[i]);
  }
  ff_append(&q, &replacement);
  front.retired = true;
  assert(ff_pop_retired(&q) == &front);
  assert(ff_pop_retired(&q) == &discarded[99]);
  assert(!ff_pop_retired(&q) && q.first == &replacement);
}

static void release_gate() {
  ff_order q{};
  ff_point displayed{}, discarded{}, replacement{};
  ff_append(&q, &displayed);
  ff_append(&q, &discarded);
  ff_append(&q, &replacement);
  discarded.retired = true;
  assert(!ff_pop_retired(&q));
  displayed.retired = true;
  assert(ff_pop_retired(&q) == &displayed);
  assert(ff_pop_retired(&q) == &discarded);
  assert(q.count == 1 && !ff_pop_retired(&q));
  replacement.retired = true;
  assert(ff_pop_retired(&q) == &replacement && !q.first && !q.last && !q.count);
  // Test-only, EBUSY, rejection and cancellation lack a successful commit.
  int locks = 1;
  std::shared_ptr<void> front(
      &locks, ff::BrowserUse{{}, [](void *n) { --*static_cast<int *>(n); }, 5});
  auto sample = front;
  assert(front.use_count() == 2);
  sample.reset();
  assert(ff::browser_use(front)->acquire == 5);
  assert(front.use_count() == 1);
  assert(locks == 1);
  front.reset();
  assert(!locks);
}
static void fallback_copy_lease() {
  ff::FramePair pair;
  auto source = std::make_shared<int>(42);
  std::weak_ptr<int> reader = source;
  pair.capture.copy_source = std::move(source);
  pair.captured();
  pair.submitted();
  assert(!reader.expired());
  assert(!pair.shown.producer_buffer);
  assert(!ff::native_scanout(pair.shown, 1920, 1920));
  pair.shown.copy_source.reset();
  assert(reader.expired());
}

static void worker_replacement() {
  auto worker = std::make_shared<int>(8);
  ff::MediaReceipt old{1, worker};
  assert(old.matches(worker));
  worker.reset();
  assert(!old.matches(worker));
  worker = std::make_shared<int>(8);
  assert(!old.matches(worker));
  ff::MediaReceipt current{1, worker};
  assert(current.matches(worker));
}

int main() {
  ff::PageProgress page{1};
  assert(!page.expired(5'200'000'001));
  assert(page.expired(1 + ff::writer_timeout_ns));
  page.accepted = 9'500'000'001;
  assert(!page.expired(12'500'000'000));
  assert(page.expired(12'500'000'001));
  worker_replacement();
  fallback_copy_lease();
  static_assert(ff::oriented_panel(1920, 1920, 90).rotated);
  static_assert(ff::oriented_panel(3840, 2160, 270).width == 2160);
  static_assert(ff::oriented_panel(3840, 2160, 180).height == 2160);
  static_assert(ff::panel_degrees("90 junk") == 0);
  static_assert(ff::panel_degrees("90\r") == 0);
  static_assert(ff::panel_degrees("corrupt") == 0);
  static_assert(ff::panel_point(0, 0, 3840, 2160, 90).first == 2159);
  static_assert(ff::panel_point(0, 0, 3840, 2160, 180).second == 2159);
  static_assert(ff::panel_point(0, 0, 3840, 2160, 270).second == 3839);
  constexpr auto square = ff::panel_layout(1920, 1920, false);
  static_assert(square.width == 1920 && square.height == 1920 &&
                !square.rotated);
  constexpr auto rotated = ff::panel_layout(3840, 2160, false);
  static_assert(rotated.width == 2160 && rotated.height == 3840 &&
                rotated.rotated);
  static_assert(!ff::panel_layout(3840, 2160, true).rotated);
  repeated_discard();
  release_gate();
  reservations();
  browser_events({0, 33334}, false);
  browser_events({66668, 16667, 16667}, false);
  browser_events({316673, 16667}, false);
  browser_events({21277}, false);
  browser_events({8333}, true);
  cover_pixels();
  scanout_lease();
  cadence();
  media_deadlines();
}
