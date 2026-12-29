#pragma once
#include <cstdint>
#include <memory>
namespace ff {
// A cached worker can restart on the live URL without changing occurrence.
// File descriptor numbers and frame sequences may both be reused.
struct MediaReceipt {
  uint64_t sequence = 0;
  std::weak_ptr<int> worker;
  bool matches(const std::shared_ptr<int> &current) const {
    return current && worker.lock() == current;
  }
};

// Type-tagged lease. The DRM owner never imports render-node handles.
struct BrowserUse {
  std::shared_ptr<void> server;
  void (*unlock)(void *);
  int acquire;
  void operator()(void *p) const { unlock(p); }
};
inline const BrowserUse *browser_use(const std::shared_ptr<void> &lease) {
  return std::get_deleter<BrowserUse>(lease);
}
} // namespace ff
