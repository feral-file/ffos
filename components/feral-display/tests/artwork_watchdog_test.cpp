#include "ff/artwork_watchdog.hpp"
#include "ff/json.hpp"

#include <sys/prctl.h>
#include <sys/wait.h>
#include <unistd.h>

#include <csignal>
#include <fstream>
#include <iostream>
#include <thread>
#include <vector>

namespace fs = std::filesystem;
using namespace std::chrono_literals;
using State = ff::ArtworkWatchdog::State;

void check(bool condition, const char* reason) {
  if (!condition) throw std::runtime_error(reason);
}

// No compositor, no DevTools and no cooperation from a stopped renderer.
struct Browser {
  pid_t pid = fork();
  ff::ArtworkWatchdog watch;

  explicit Browser(pid_t group = 0) {
    if (pid == 0) {
      if (prctl(PR_SET_PDEATHSIG, SIGKILL) || setpgid(0, group)) _exit(1);
      std::vector<char> pages(8 * 1024 * 1024, 1);
      raise(SIGSTOP);
      _exit(pages.front());
    }
    int status;
    check(pid > 0 && waitpid(pid, &status, WUNTRACED) == pid && WIFSTOPPED(status), "Stop fixture");
  }
  void expect_killed(const char* reason) {
    int status = 0;
    for (int i = 0; i < 100; ++i) {
      if (waitpid(pid, &status, WNOHANG) == pid) {
        pid = -1;
        check(WIFSIGNALED(status) && WTERMSIG(status) == SIGKILL, reason);
        return;
      }
      std::this_thread::sleep_for(25ms);
    }
    throw std::runtime_error(reason);
  }
  ~Browser() {
    if (watch.pid > 0) {
      auto child = watch.pid;
      watch.stop();
      waitpid(child, nullptr, 0);
    }
    if (pid > 0) {
      kill(pid, SIGKILL);
      waitpid(pid, nullptr, 0);
    }
  }
};

int main(int argc, char** argv) {
  if (argc == 5) return ff::artwork_watchdog_main(argc, argv);
  if (argc != 2) return 2;
  auto dir = fs::temp_directory_path() / ff::uuid();
  fs::create_directory(dir);
  try {
    const auto local = dir / "policy.json";
    auto policy = [](int cap) {
      return ff::Json{{"maxPssMiB", cap}, {"maxResidentGttMiB", 3072},
                      {"sampleIntervalMs", 100}, {"consecutiveSamples", 2}};
    };
    std::ofstream(local) << policy(4096);
    Browser first;
    first.watch = ff::ArtworkWatchdog::start(first.pid, argv[1], local);
    std::this_thread::sleep_for(400ms);
    check(first.watch.state() == State::watching, "Healthy first watch");
    std::ofstream(local) << policy(1);
    Browser second;
    // A second child in the same group makes a launcher-only signal
    // observable without leaving orphaned test processes.
    Browser broker(second.pid);
    second.watch = ff::ArtworkWatchdog::start(second.pid, argv[1], local);
    // The parent never reads the channel or sends a signal during enforcement.
    second.expect_killed("Watchdog must enforce without host polling");
    broker.expect_killed("Release the entire browser group");
    check(second.watch.state() == State::exceeded && second.watch.state() == State::exceeded,
          "Keep memory reason across browser exit and host rechecks");
    check(first.watch.state() == State::watching && waitpid(first.pid, nullptr, WNOHANG) == 0,
          "A simultaneous browser keeps its own policy and process group");
    kill(first.watch.pid, SIGKILL);
    for (int i = 0; i < 100 && first.watch.state() == State::watching; ++i)
      std::this_thread::sleep_for(10ms);
    check(first.watch.state() == State::lost, "A lost watchdog is not a memory failure");
  } catch (const std::exception& e) {
    fs::remove_all(dir);
    std::cerr << e.what() << '\n';
    return 1;
  }
  fs::remove_all(dir);
}
