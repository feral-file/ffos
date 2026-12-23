// Read-only FF1 diagnostic for one PublicBrowser::browserPid.
#include "ff/artwork_memory.hpp"
#include <charconv>
#include <iostream>
#include <stdexcept>
#include <string>

int main(int argc, char** argv) try {
  if (argc != 3 && argc != 4) throw std::runtime_error("Usage: artwork-memory HOST_PID BROWSER_PID [PROC_ROOT]");
  auto pid = [](std::string_view text) {
    int value = 0;
    auto end = text.data() + text.size();
    auto parsed = std::from_chars(text.data(), end, value);
    if (parsed.ec != std::errc{} || parsed.ptr != end || value <= 0) throw std::runtime_error("Invalid PID");
    return value;
  };
  const int host = pid(argv[1]), launcher = pid(argv[2]);
  const std::filesystem::path proc = argc == 4 ? argv[3] : "/proc";
  auto sample = ff::measure_artwork_memory(host, launcher, proc);
  std::cout << "{\"browserPid\":" << launcher << ",\"startTicks\":" << sample.start_ticks
            << ",\"processes\":" << sample.processes << ",\"pssBytes\":" << sample.pss_bytes
            << ",\"drmClients\":" << sample.drm_clients << ",\"residentGttBytes\":" << sample.gtt_bytes
            << ",\"residentVramBytes\":" << sample.vram_bytes << "}\n";
  return 0;
} catch (const std::exception& error) {
  std::cerr << "Discarding artwork memory sample: " << error.what() << '\n';
  return 1;
}
