#pragma once

#include <filesystem>
#include <sys/types.h>

namespace ff {
// One private channel and one process per browser. The host owns reaping
// alongside retired browsers; no wait on the compositor's frame path.
struct ArtworkWatchdog {
  pid_t pid = -1;
  int channel = -1;
  enum class State { watching, exceeded, lost };

  static ArtworkWatchdog start(pid_t browser, const std::filesystem::path& packaged,
                               const std::filesystem::path& local);
  State state() const;
  void stop();
};

int artwork_watchdog_main(int argc, char** argv);
}  // namespace ff
