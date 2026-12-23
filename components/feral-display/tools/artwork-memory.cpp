// Read-only FF1 diagnostic for one PublicBrowser::browserPid, outside the frame loop.
// Never combine PSS and GPU counts: mappings can overlap, and different DRM clients
// can import the same buffers. These are observations, not a kill decision.
#include <charconv>
#include <cstdint>
#include <filesystem>
#include <fstream>
#include <iostream>
#include <set>
#include <sstream>
#include <stdexcept>
#include <string>
#include <vector>

namespace {
namespace fs = std::filesystem;

int pid_number(const std::string& text) {
  int pid = 0;
  auto end = text.data() + text.size();
  auto result = std::from_chars(text.data(), end, pid);
  if (result.ec != std::errc{} || result.ptr != end || pid <= 0)
    throw std::runtime_error("Invalid PID");
  return pid;
}

std::ifstream open_file(const fs::path& path) {
  std::ifstream input(path);
  if (!input) throw std::runtime_error("Cannot read " + path.string());
  input.exceptions(std::ios::badbit);
  return input;
}

// /proc/PID/stat fields 4 and 22. The command can contain spaces and ')'.
struct Identity {
  int parent;
  uint64_t start;
  bool operator==(const Identity&) const = default;
};

Identity identity(const fs::path& process) {
  auto input = open_file(process / "stat");
  std::string line;
  std::getline(input, line);
  const auto close = line.rfind(')');
  if (close == std::string::npos) throw std::runtime_error("Missing process name");
  std::istringstream fields(line.substr(close + 1));
  std::string field;
  Identity result{};
  fields >> field >> result.parent;
  for (int n = 5; n < 22; ++n) fields >> field;
  if (!(fields >> result.start)) throw std::runtime_error("Missing process start time");
  return result;
}

uint64_t bytes(std::istringstream& fields) {
  uint64_t value;
  std::string unit;
  if (!(fields >> value)) throw std::runtime_error("Missing memory size");
  if (!(fields >> unit) || unit == "B") return value;
  if (unit == "KiB" || unit == "kB") return value * 1024;
  if (unit == "MiB") return value * 1024 * 1024;
  if (unit == "GiB") return value * 1024 * 1024 * 1024;
  throw std::runtime_error("Unknown memory unit " + unit);
}

uint64_t pss(const fs::path& process) {
  auto input = open_file(process / "smaps_rollup");
  std::string line;
  while (std::getline(input, line)) {
    if (line.starts_with("Pss:")) {
      std::istringstream fields(line.substr(4));
      return bytes(fields);
    }
  }
  throw std::runtime_error("Missing PSS");
}

struct Sample {
  uint64_t pss_bytes = 0, gtt_bytes = 0, vram_bytes = 0;
  std::set<std::pair<std::string, std::string>> clients;
  std::set<int> processes;

  void read_fd(const fs::path& path) {
    auto input = open_file(path);
    std::string line, driver, device, client;
    uint64_t gtt = 0, vram = 0;
    bool have_gtt = false, have_vram = false;
    while (std::getline(input, line)) {
      if (!line.starts_with("drm-")) continue;
      std::istringstream fields(line);
      std::string key;
      fields >> key;
      if (key == "drm-driver:") fields >> driver;
      if (key == "drm-pdev:") fields >> device;
      if (key == "drm-client-id:") fields >> client;
      if (key == "drm-resident-gtt:") { gtt = bytes(fields); have_gtt = true; }
      if (key == "drm-resident-vram:") { vram = bytes(fields); have_vram = true; }
    }
    if (driver != "amdgpu") return;
    if (device.empty() || client.empty() || !have_gtt || !have_vram)
      throw std::runtime_error("Incomplete AMDGPU client counters");
    if (clients.emplace(device, client).second) {
      gtt_bytes += gtt;
      vram_bytes += vram;
    }
  }
};

Sample measure(const fs::path& proc, int host, int launcher, Identity root) {
  Sample result;
  std::vector<std::pair<int, int>> pending{{launcher, host}};
  while (!pending.empty()) {
    auto [pid, parent] = pending.back();
    pending.pop_back();
    if (!result.processes.insert(pid).second) continue;
    auto process = proc / std::to_string(pid);
    auto before = identity(process);
    if (before.parent != parent) throw std::runtime_error("Worker changed parent");
    result.pss_bytes += pss(process);
    for (const auto& fd : fs::directory_iterator(process / "fdinfo"))
      result.read_fd(fd.path());
    // A child can belong to a non-leader thread and bwrap creates a new session.
    for (const auto& task : fs::directory_iterator(process / "task")) {
      auto children = open_file(task.path() / "children");
      std::string child;
      while (children >> child) pending.emplace_back(pid_number(child), pid);
    }
    if (identity(process) != before) throw std::runtime_error("Worker changed during sample");
  }
  if (identity(proc / std::to_string(launcher)) != root)
    throw std::runtime_error("Launcher changed during sample");
  return result;
}
}  // namespace

int main(int argc, char** argv) try {
  if (argc != 3 && argc != 4) throw std::runtime_error("Usage: artwork-memory HOST_PID BROWSER_PID [PROC_ROOT]");
  const int host = pid_number(argv[1]), launcher = pid_number(argv[2]);
  const fs::path proc = argc == 4 ? argv[3] : "/proc";
  auto root = identity(proc / std::to_string(launcher));
  auto sample = measure(proc, host, launcher, root);
  std::cout << "{\"browserPid\":" << launcher << ",\"startTicks\":" << root.start
            << ",\"processes\":" << sample.processes.size() << ",\"pssBytes\":" << sample.pss_bytes
            << ",\"drmClients\":" << sample.clients.size() << ",\"residentGttBytes\":" << sample.gtt_bytes
            << ",\"residentVramBytes\":" << sample.vram_bytes << "}\n";
  return 0;
} catch (const std::exception& error) {
  std::cerr << "Discarding artwork memory sample: " << error.what() << '\n';
  return 1;
}
