#pragma once

#include "ff/artwork_memory.hpp"
#include <atomic>
#include <chrono>
#include <condition_variable>
#include <memory>
#include <mutex>
#include <thread>

namespace ff {
struct ArtworkMemoryPolicy {
  uint64_t max_pss_bytes, max_gtt_bytes;
  std::chrono::milliseconds interval;
  unsigned consecutive;

  static ArtworkMemoryPolicy load(const std::filesystem::path& packaged,
                                  const std::filesystem::path& local);
};

// Require repeated observations of the same limit on the same browser.
class MemoryPressure {
 public:
  enum class Limit { none, pss, gtt };
  Limit update(const ArtworkMemoryPolicy& policy, const ArtworkMemory& sample);
 private:
  unsigned pss_ = 0, gtt_ = 0;
};

// Only the latest artwork is eligible. A result belongs to the exact browser
// that requested it, even if the next one gets the same URL or process ID.
class ArtworkMemoryMonitor {
 public:
  ArtworkMemoryMonitor(int host, std::filesystem::path packaged, std::filesystem::path local,
                       std::filesystem::path proc = "/proc");
  ~ArtworkMemoryMonitor();
  std::shared_ptr<const std::atomic_bool> watch(int launcher);
 private:
  void run();
  int host_;
  std::filesystem::path packaged_, local_, proc_;
  std::mutex mutex_;
  std::condition_variable changed_;
  bool stopping_ = false;
  int launcher_ = -1;
  std::weak_ptr<std::atomic_bool> target_;
  uint64_t generation_ = 0;
  std::thread worker_;
};
}  // namespace ff
