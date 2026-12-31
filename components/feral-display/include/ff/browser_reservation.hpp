#pragma once
#include <cstdint>
namespace ff {
// Measure demand across bursts, never infer oversupply from one short gap.
struct BrowserReservation {
  int64_t start = 0, busy_until = 0, input_until = 0;
  unsigned arrivals = 0;
  void observe(int64_t now, int64_t period) {
    if (!start || now - start > 16 * period) {
      start = now;
      arrivals = 0;
      return;
    }
    ++arrivals;
    if (now - start >= 8 * period) {
      if (arrivals * period * 10 > (now - start) * 11)
        busy_until = now + 8 * period;
      arrivals = 0;
      start = now;
    }
  }
  const char *replace(bool confirmed, bool successor_ready, int64_t ready,
                      int64_t now, int64_t period) const {
    if (!confirmed || !successor_ready)
      return nullptr;
    if (!ready)
      return "unready";
    if (now < input_until)
      return "input";
    if (now < busy_until)
      return "pressure";
    if (now - ready >= 2 * period)
      return "age";
    return nullptr;
  }
};
} // namespace ff
