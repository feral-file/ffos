#pragma once

#include "ff/artwork_memory.hpp"
#include <chrono>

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
}  // namespace ff
