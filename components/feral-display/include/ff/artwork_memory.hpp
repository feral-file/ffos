#pragma once

#include <cstdint>
#include <filesystem>

namespace ff {
// Process PSS and client residency can overlap. Never add these counters.
struct ArtworkMemory {
  uint64_t start_ticks, processes, pss_bytes, drm_clients, gtt_bytes, vram_bytes;
};

// Blocking diagnostic. Throws if the sample is incomplete or the launcher
// isn't a direct child of this host. Use only off the presentation loop.
ArtworkMemory measure_artwork_memory(int host, int launcher, const std::filesystem::path& proc = "/proc");
}  // namespace ff
