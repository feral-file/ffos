// Load only the role needed in this process. In particular, the limited-address-
// space media decoder must not map Chromium or initialize the Go runtime.
#include "ff/artwork_watchdog.hpp"
#include "ff/gamepad_events.hpp"
#include <cerrno>
#include <cstdlib>
#include <unistd.h>
#include <dlfcn.h>
#include <filesystem>
#include <fstream>
#include <iostream>
#include <string_view>

int launch_sandbox(int argc, char** argv);
// Artwork is the first thing the kernel OOM killer takes, before the playback
// host and every daemon. Chromium lowers its own processes again (0-300), but
// the launcher, the outer bwrap and the network broker keep 1000, and bwrap's
// --die-with-parent takes the whole artwork with them. Best effort: artwork
// must still start where /proc is read-only.
static void die_first() { std::ofstream("/proc/self/oom_score_adj") << 1000; }
__attribute__((no_stack_protector)) int main(int argc, char** argv) {
  std::string_view role = argc > 1 ? argv[1] : "";
  if (role == "--artwork-watchdog") return ff::artwork_watchdog_main(argc, argv);
  const char* library = "libff_host.so";
  const char* symbol = "ff_host";
  bool cef_child = false;
  int gamepad_relay = -1;
  if (role == "--launch-browser" || role == "--launch-capture" || role == "--launch-media") {
    // A user service cannot raise its own priority. Let CEF and its
    // descendants yield to the watchdog and the compositor under contention.
    if (role == "--launch-browser") {
      errno = 0;
      if (nice(5) == -1 && errno) std::perror("Artwork priority");
    }
    die_first();
    return launch_sandbox(argc, argv);
  }
  if (role == "host" || role == "capture-host" || role == "capture-inside" || role == "inside" ||
      role == "broker" || role == "serve" || role == "capture-relay" || role == "relay") {
    library = "libff_network.so";
    symbol = "ff_network";
  } else if (role == "--decode") {
    library = "media/libff_decode.so";
    symbol = "ff_decode";
  } else {
    for (int i = 1; i < argc; ++i) {
      const std::string_view argument = argv[i];
      if (constexpr std::string_view name = "--gamepad-relay="; argument.starts_with(name))
        gamepad_relay = std::atoi(argv[i] + name.size());
      // Older downloaders passed --cef directly with the debug port first.
      if (argument == "--ffos-headless" && role != "--cef" && !cef_child) return 2;
      if (argument == "--cef" || argument.starts_with("--type=")) {
        library = "libff_browser.so";
        symbol = "ff_browser";
        if (argument.starts_with("--type=")) {
          cef_child = true;
          break;
        }
      }
    }
  }
  if (std::string_view(symbol) == "ff_browser" && !cef_child) {
    die_first();
    if (gamepad_relay > 2) ff::join_gamepad_relay(gamepad_relay);
  }
  std::error_code executable_error;
  auto executable = std::filesystem::canonical("/proc/self/exe", executable_error);
  // The headless worker gives Chromium an absolute subprocess path. A
  // sandboxed child may be unable to resolve its executable through procfs.
  if (executable_error && cef_child) {
    const std::filesystem::path child_path(argv[0]);
    if (child_path.is_absolute() && child_path.filename() == "feral-display")
      executable = std::filesystem::canonical(child_path, executable_error);
  }
  if (executable_error) {
    std::cerr << "Cannot resolve feral-display executable: " << executable_error.message() << '\n';
    return 1;
  }
  const auto path = executable.parent_path() / library;
  void* module = dlopen(path.c_str(), RTLD_NOW | RTLD_LOCAL);
  auto entry = module ? reinterpret_cast<int (*)(int,char**)>(dlsym(module, symbol)) : nullptr;
  if (!entry) {
    std::cerr << dlerror() << '\n';
    return 1;
  }
  return entry(argc, argv);
}
