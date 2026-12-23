#include "ff/artwork_memory_policy.hpp"
#include "ff/json.hpp"

#include <fstream>
#include <iostream>
#include <stdexcept>

namespace fs = std::filesystem;
using namespace std::chrono_literals;
using Limit = ff::MemoryPressure::Limit;

void check(bool condition, const char* reason) {
  if (!condition) throw std::runtime_error(reason);
}

int main(int argc, char** argv) {
  if (argc != 2) return 2;
  auto dir = fs::temp_directory_path() / ff::uuid();
  fs::create_directory(dir);
  try {
    auto local = dir / "artwork-memory.json";
    auto load = [&] { return ff::ArtworkMemoryPolicy::load(argv[1], local); };
    auto packaged = load();
    constexpr uint64_t mib = 1024 * 1024;
    // Use the actual package file; changing its numbers must not require a
    // change to this test or to the player binary.
    check(packaged.max_gtt_bytes && packaged.max_pss_bytes, "Missing packaged limits");
    auto config = ff::Json{{"maxPssMiB", 4096}, {"maxResidentGttMiB", 3072},
                           {"sampleIntervalMs", 100}, {"consecutiveSamples", 2}};
    std::ofstream(local) << config;
    auto policy = load();
    ff::MemoryPressure pressure;
    ff::ArtworkMemory sample{};
    sample.pss_bytes = 4096 * mib;
    check(pressure.update(policy, sample) == Limit::none, "Allow a single spike");
    sample.pss_bytes = 559 * mib;
    sample.gtt_bytes = 3456 * mib;
    check(pressure.update(policy, sample) == Limit::none, "Independent pressure counters");
    check(pressure.update(policy, sample) == Limit::gtt, "Sustained Orchids GTT pressure");
    sample.gtt_bytes = 479 * mib;
    sample.pss_bytes = 3338 * mib;
    check(pressure.update(policy, sample) == Limit::none, "Cargo fits");
    sample.pss_bytes = 4096 * mib;
    check(pressure.update(policy, sample) == Limit::none && pressure.update(policy, sample) == Limit::pss,
          "PSS boundary is inclusive");

    // Use one monitor across multiple launches. The first and last launches
    // must not inherit a result even when the fixture uses the same PID.
    auto process = dir / "20";
    fs::create_directories(process / "fdinfo");
    fs::create_directories(process / "task/20");
    std::ofstream(process / "task/20/children") << "";
    std::ofstream(process / "stat") << "20 (test) S 10 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 123 0";
    std::ofstream(process / "smaps_rollup") << "Pss: 1048576 kB\n";
    ff::ArtworkMemoryMonitor monitor(10, argv[1], local, dir);
    auto first = monitor.watch(20);
    std::this_thread::sleep_for(350ms);
    check(!first->load(), "Initial 4 GiB limit");
    config["maxPssMiB"] = 512;
    std::ofstream(local) << config;
    auto second = monitor.watch(20);
    for (int i = 0; i < 100 && !second->load(); ++i) std::this_thread::sleep_for(20ms);
    check(second->load() && !first->load(), "Reload a lower limit only on the new browser");
    config["maxPssMiB"] = 4096;
    std::ofstream(local) << config;
    auto third = monitor.watch(20);
    std::this_thread::sleep_for(350ms);
    check(!third->load(), "Reload a higher limit without restarting");
    config["maxPssMiB"] = 512;
    for (auto invalid : {ff::Json(-1), ff::Json(0), ff::Json(65537), ff::Json(4.5), ff::Json("1024")}) {
      config["maxResidentGttMiB"] = invalid;
      std::ofstream(local) << config;
      check(load().max_pss_bytes == packaged.max_pss_bytes, "Reject the whole invalid policy");
    }
    for (auto invalid : {"{}", "{"}) {
      std::ofstream(local) << invalid;
      check(load().max_pss_bytes == packaged.max_pss_bytes, "Invalid override falls back");
    }
  } catch (const std::exception& e) {
    fs::remove_all(dir);
    std::cerr << e.what() << '\n';
    return 1;
  }
  fs::remove_all(dir);
}
