#pragma once
#include "ff/json.hpp"
#include <condition_variable>
#include <cstddef>
#include <cstdint>
#include <deque>
#include <filesystem>
#include <mutex>
#include <string>
#include <thread>

namespace ff {

struct WorkFilesLimits {
  uint64_t max_file_bytes = 128ULL * 1024 * 1024;
  uint64_t max_work_bytes = 512ULL * 1024 * 1024;
  uint64_t max_total_bytes = 2ULL * 1024 * 1024 * 1024;
  size_t max_files_per_work = 500;
};

struct WorkDownloadResult {
  bool ok = false;
  std::string filename;
  std::string error;
};

// Stable, filesystem-safe folder key for a work's canonical DP-1 source.
std::string work_files_key(const std::string& source);
bool valid_work_files_key(const std::string& key);
bool valid_download_guid(const std::string& guid);

// Human-readable title extracted from an occurrence's item metadata (or empty).
std::string work_files_title(const Json& item);

// Strips directories, control characters, leading dots and excess length from a
// browser download's suggested filename while preserving its extension.
std::string sanitize_download_filename(const std::string& raw);

// Safely unlinks <profile_dir>/downloads/<guid> without following symlinks on
// either "downloads" or "<guid>".
void remove_staged_download(const std::filesystem::path& profile_dir, const std::string& guid);

// Synchronously opens <profile_dir>/downloads/<guid> without following
// symlinks, validates it, and commits it into <root>/<work_key>/<filename>.
WorkDownloadResult commit_work_download(const std::filesystem::path& root,
                                        const std::string& work_key,
                                        const std::filesystem::path& profile_dir,
                                        const std::string& guid,
                                        const std::string& suggested_name,
                                        const WorkFilesLimits& limits = {});

// Bounded single-thread background committer so copying and fsyncing up to
// 128 MiB of downloaded output never stalls ff_host's presentation/socket loop.
class WorkFilesCommitter {
 public:
  explicit WorkFilesCommitter(std::filesystem::path root, WorkFilesLimits limits = {});
  ~WorkFilesCommitter();
  WorkFilesCommitter(const WorkFilesCommitter&) = delete;
  WorkFilesCommitter& operator=(const WorkFilesCommitter&) = delete;

  // Opens and unlinks the staged download on the caller's thread (O(1),
  // symlink-safe, survives profile teardown), then queues the copy+fsync+link
  // onto the background worker. Returns false if rejected before enqueue.
  bool enqueue(const std::string& occurrence_id,
               const std::string& work_key,
               const std::filesystem::path& profile_dir,
               const std::string& guid,
               const std::string& suggested_name);

  // Blocks until all queued commits finish (for tests and graceful shutdown).
  void flush();

 private:
  struct Job {
    int src_fd = -1;
    uint64_t size = 0;
    std::string occurrence_id;
    std::string work_key;
    std::string suggested_name;
  };
  void run();

  std::filesystem::path root_;
  WorkFilesLimits limits_;
  std::mutex mutex_;
  std::condition_variable cv_;
  std::condition_variable idle_cv_;
  std::deque<Job> queue_;
  bool busy_ = false;
  bool stopping_ = false;
  std::thread worker_;
};

// Injected via Page.addScriptToEvaluateOnNewDocument into top-level artist web
// works so window.ff1?.showFiles() and window.ff1?.hideFiles() reach the host
// through the private __ff1Bridge CDP binding. Same-process child iframes also
// have the internal binding removed and receive no window.ff1 object.
inline constexpr const char* work_files_bridge_script = R"JS((() => {
  let bridge = typeof globalThis.__ff1Bridge === 'function' ? globalThis.__ff1Bridge : null;
  if (bridge) {
    try { delete globalThis.__ff1Bridge; } catch (_) {}
  }
  if (window !== window.top) return;
  const invoke = (action) => {
    const fn = bridge || (typeof globalThis.__ff1Bridge === 'function' ? globalThis.__ff1Bridge : null);
    if (fn) {
      if (!bridge) {
        bridge = fn;
        try { delete globalThis.__ff1Bridge; } catch (_) {}
      }
      try { fn(action); } catch (_) {}
    }
  };
  const api = Object.freeze({
    showFiles() { invoke('showFiles'); },
    hideFiles() { invoke('hideFiles'); },
  });
  try {
    Object.defineProperty(window, 'ff1', {
      value: api,
      writable: false,
      enumerable: true,
      configurable: false,
    });
  } catch (_) {}
})();)JS";

}  // namespace ff
