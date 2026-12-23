#include "ff/artwork_memory_policy.hpp"
#include "ff/json.hpp"
#include <fcntl.h>
#include <sys/stat.h>
#include <unistd.h>
#include <iostream>

namespace ff {
namespace {
ArtworkMemoryPolicy read_policy(const std::filesystem::path& path) {
  // A malformed override must not stall the monitor or relax one of the caps.
  int fd = open(path.c_str(), O_RDONLY | O_NONBLOCK | O_CLOEXEC | O_NOFOLLOW);
  if (fd < 0) throw std::runtime_error("Cannot open memory policy");
  struct stat info{};
  char data[4097];
  auto size = fstat(fd, &info) == 0 && S_ISREG(info.st_mode) ? read(fd, data, sizeof data) : -1;
  close(fd);
  require(size > 0 && size < ssize_t(sizeof data) && size == info.st_size,
          "invalid_params", "Invalid memory policy file");
  auto doc = parse(std::string_view(data, size));
  fields(doc, {"maxPssMiB", "maxResidentGttMiB", "sampleIntervalMs", "consecutiveSamples"});
  auto number = [&](const char* key, unsigned low, unsigned high) {
    const auto& value = doc.at(key);
    require(value.is_number_unsigned() && value >= low && value <= high,
            "invalid_params", std::string("Invalid memory policy field: ") + key);
    return value.get<unsigned>();
  };
  constexpr uint64_t mib = 1024 * 1024;
  return {number("maxPssMiB", 1, 65536) * mib, number("maxResidentGttMiB", 1, 65536) * mib,
          std::chrono::milliseconds(number("sampleIntervalMs", 100, 10000)),
          number("consecutiveSamples", 1, 20)};
}
}  // namespace

ArtworkMemoryPolicy ArtworkMemoryPolicy::load(const std::filesystem::path& packaged,
                                               const std::filesystem::path& local) {
  try {
    if (std::filesystem::exists(local)) return read_policy(local);
  } catch (const std::exception& e) {
    std::cerr << local << ": " << e.what() << "; using packaged memory policy\n";
  }
  return read_policy(packaged);
}

MemoryPressure::Limit MemoryPressure::update(const ArtworkMemoryPolicy& policy,
                                             const ArtworkMemory& sample) {
  pss_ = sample.pss_bytes >= policy.max_pss_bytes ? pss_ + 1 : 0;
  gtt_ = sample.gtt_bytes >= policy.max_gtt_bytes ? gtt_ + 1 : 0;
  if (pss_ >= policy.consecutive) return Limit::pss;
  if (gtt_ >= policy.consecutive) return Limit::gtt;
  return Limit::none;
}

ArtworkMemoryMonitor::ArtworkMemoryMonitor(int host, std::filesystem::path packaged,
                                           std::filesystem::path local, std::filesystem::path proc)
    : host_(host), packaged_(std::move(packaged)), local_(std::move(local)),
      proc_(std::move(proc)), worker_([this] { run(); }) {}

ArtworkMemoryMonitor::~ArtworkMemoryMonitor() {
  {
    std::lock_guard lock(mutex_);
    stopping_ = true;
  }
  changed_.notify_one();
  worker_.join();
}

std::shared_ptr<const std::atomic_bool> ArtworkMemoryMonitor::watch(int launcher) {
  std::lock_guard lock(mutex_);
  launcher_ = launcher;
  auto flag = std::make_shared<std::atomic_bool>(false);
  target_ = flag;
  ++generation_;
  changed_.notify_one();
  return flag;
}

void ArtworkMemoryMonitor::run() {
  std::unique_lock lock(mutex_);
  uint64_t generation = 0;
  while (!stopping_) {
    changed_.wait(lock, [&] { return stopping_ || generation != generation_; });
    if (stopping_) break;
    generation = generation_;
    const auto target = target_;
    const int pid = launcher_;
    lock.unlock();
    try {
      auto policy = ArtworkMemoryPolicy::load(packaged_, local_);
      MemoryPressure pressure;
      bool warned = false;
      while (true) {
        lock.lock();
        const bool cancelled = changed_.wait_for(lock, policy.interval,
            [&] { return stopping_ || generation != generation_; });
        lock.unlock();
        if (cancelled || target.expired()) break;
        try {
          auto sample = measure_artwork_memory(host_, pid, proc_);
          auto limit = pressure.update(policy, sample);
          if (limit == MemoryPressure::Limit::none) continue;
          std::cerr << "Artwork memory limit (" << (limit == MemoryPressure::Limit::pss ? "PSS" : "GTT")
                    << ") browserPid=" << pid << " pssBytes=" << sample.pss_bytes
                    << " residentGttBytes=" << sample.gtt_bytes << '\n';
          if (auto flag = target.lock()) flag->store(true);
          break;
        } catch (const std::exception& e) {
          pressure = {};
          if (!warned) std::cerr << "Incomplete memory sample for " << pid << ": " << e.what() << '\n';
          warned = true;
        }
      }
    } catch (const std::exception& e) {
      std::cerr << packaged_ << ": " << e.what() << "; skipping memory checks for " << pid << '\n';
    }
    lock.lock();
  }
}
}  // namespace ff
