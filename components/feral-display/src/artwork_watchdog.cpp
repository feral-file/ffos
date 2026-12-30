#include "ff/artwork_watchdog.hpp"
#include "ff/artwork_memory_policy.hpp"

#include <fcntl.h>
#include <poll.h>
#include <spawn.h>
#include <sys/prctl.h>
#include <sys/socket.h>
#include <sys/syscall.h>
#include <unistd.h>

#include <cerrno>
#include <csignal>
#include <cstdio>
#include <system_error>

extern char** environ;

namespace ff {
namespace {
constexpr int channel = 3, target = 4;
// Linux 6.9+, including FF1's 6.18 kernel. Build headers may predate pidfd groups.
constexpr unsigned signal_process_group = 1U << 2;
constexpr char exceeded = 'M';

struct Fd {
  int fd;
  ~Fd() { if (fd >= 0) close(fd); }
};

void check(int error) {
  if (error) throw std::system_error(error, std::generic_category(), "Artwork watchdog");
}

struct Actions {
  posix_spawn_file_actions_t value;
  Actions() { check(posix_spawn_file_actions_init(&value)); }
  ~Actions() { posix_spawn_file_actions_destroy(&value); }
};
}  // namespace

ArtworkWatchdog ArtworkWatchdog::start(pid_t browser, const std::filesystem::path& packaged,
                                       const std::filesystem::path& local) {
  if (browser <= 1 || getpgid(browser) != browser)
    throw std::runtime_error("Artwork launcher must lead its own group");
  Fd process{int(syscall(SYS_pidfd_open, browser, 0))};
  if (process.fd < 0) check(errno);
  int pair[2];
  if (socketpair(AF_UNIX, SOCK_SEQPACKET | SOCK_CLOEXEC | SOCK_NONBLOCK, 0, pair)) check(errno);
  Fd parent{pair[0]}, child{pair[1]};
  // Preserve the pidfd even when opening it returned fd 3.
  Fd source{fcntl(process.fd, F_DUPFD_CLOEXEC, 5)};
  if (source.fd < 0) check(errno);
  Actions actions;
  check(posix_spawn_file_actions_adddup2(&actions.value, child.fd, 3));
  check(posix_spawn_file_actions_adddup2(&actions.value, source.fd, target));
  check(posix_spawn_file_actions_addclosefrom_np(&actions.value, 5));
  std::string self = "/proc/self/exe", role = "--artwork-watchdog";
  auto pid = std::to_string(browser);
  char* args[] = {self.data(), role.data(), pid.data(), const_cast<char*>(packaged.c_str()),
                  const_cast<char*>(local.c_str()), nullptr};
  pid_t watcher;
  check(posix_spawn(&watcher, self.c_str(), &actions.value, nullptr, args, environ));
  parent.fd = -1;
  return {watcher, pair[0]};
}

ArtworkWatchdog::State ArtworkWatchdog::state() const {
  if (channel < 0) return State::watching;
  // Peek so an exit or broken pipe racing with the poll still has the reason.
  char code;
  auto size = recv(channel, &code, 1, MSG_PEEK | MSG_DONTWAIT);
  if (size == 1 && code == exceeded) return State::exceeded;
  if (size < 0 && (errno == EAGAIN || errno == EINTR)) return State::watching;
  return State::lost;
}

void ArtworkWatchdog::stop() {
  if (channel >= 0) close(channel);
  if (pid > 0) kill(pid, SIGKILL);
  *this = {};
}

int artwork_watchdog_main(int argc, char** argv) {
  if (argc != 5) return 2;
  prctl(PR_SET_NAME, "ff-art-watch");
  const auto host = getppid();
  if (prctl(PR_SET_PDEATHSIG, SIGKILL) || host <= 1 || getppid() != host) return 1;
  const int browser = std::stoi(argv[2]);
  if (browser <= 1 || getpgid(browser) != browser) return 1;
  pollfd fds[] = {{channel, POLLIN, 0}, {target, POLLIN, 0}};
  ArtworkMemoryPolicy policy{};
  try {
    policy = ArtworkMemoryPolicy::load(argv[3], argv[4]);
  } catch (const std::exception& e) {
    std::fprintf(stderr, "Artwork watchdog: %s; no valid memory policy\n", e.what());
    while (poll(fds, 2, -1) < 0 && errno == EINTR) {}
    return 0;
  }
  MemoryPressure pressure;
  bool warned = false;
  while (true) {
    int ready = poll(fds, 2, int(policy.interval.count()));
    if (ready < 0 && errno == EINTR) continue;
    if (ready != 0) return ready < 0 ? 1 : 0;
    try {
      auto sample = measure_artwork_memory(host, browser);
      auto limit = pressure.update(policy, sample);
      if (limit == MemoryPressure::Limit::none) continue;
      // Publish *before* terminating CEF. A stalled host may first observe EOF
      // on its DevTools pipe. Never fall back to a numeric PID from this process.
      if (poll(fds, 2, 0) != 0 || send(channel, &exceeded, 1, MSG_NOSIGNAL) != 1) return 0;
      int result = syscall(SYS_pidfd_send_signal, target, SIGKILL, nullptr, signal_process_group);
      int error = result < 0 ? errno : 0;
      std::fprintf(stderr, "Artwork memory limit (%s) browserPid=%d pssBytes=%llu residentGttBytes=%llu "
                   "watchdogPid=%d signalError=%d\n",
                   limit == MemoryPressure::Limit::pss ? "PSS" : "GTT", browser,
                   static_cast<unsigned long long>(sample.pss_bytes),
                   static_cast<unsigned long long>(sample.gtt_bytes), getpid(), error);
      return error ? 1 : 0;
    } catch (const std::exception& e) {
      pressure = {};
      if (!warned) std::fprintf(stderr, "Incomplete memory sample for %d: %s\n", browser, e.what());
      warned = true;
    }
  }
}
}  // namespace ff
