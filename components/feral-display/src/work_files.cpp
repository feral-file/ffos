#include "ff/work_files.hpp"
#include "ff/sha256.hpp"
#include <fcntl.h>
#include <sys/stat.h>
#include <unistd.h>
#include <algorithm>
#include <cerrno>
#include <cstring>
#include <iostream>
#include <string_view>

namespace ff {
namespace {

namespace fs = std::filesystem;

const std::string* non_empty_string(const Json& obj, const char* key) {
  auto it = obj.find(key);
  if (it == obj.end() || !it->is_string()) return nullptr;
  const auto& s = it->get_ref<const std::string&>();
  return s.empty() ? nullptr : &s;
}

std::string trim_ascii(std::string_view value) {
  size_t start = 0;
  while (start < value.size() && (value[start] == ' ' || value[start] == '\t' ||
                                  value[start] == '\r' || value[start] == '\n'))
    ++start;
  size_t end = value.size();
  while (end > start && (value[end - 1] == ' ' || value[end - 1] == '\t' ||
                         value[end - 1] == '\r' || value[end - 1] == '\n'))
    --end;
  return std::string(value.substr(start, end - start));
}

bool is_valid_utf8(std::string_view s) {
  size_t i = 0;
  while (i < s.size()) {
    unsigned char c = static_cast<unsigned char>(s[i]);
    if (c < 0x80) {
      ++i;
    } else if ((c & 0xE0) == 0xC0) {
      if (i + 1 >= s.size() || (static_cast<unsigned char>(s[i + 1]) & 0xC0) != 0x80) return false;
      unsigned cp = ((c & 0x1F) << 6) | (static_cast<unsigned char>(s[i + 1]) & 0x3F);
      if (cp < 0x80) return false;
      i += 2;
    } else if ((c & 0xF0) == 0xE0) {
      if (i + 2 >= s.size() || (static_cast<unsigned char>(s[i + 1]) & 0xC0) != 0x80 ||
          (static_cast<unsigned char>(s[i + 2]) & 0xC0) != 0x80)
        return false;
      unsigned cp = ((c & 0x0F) << 12) | ((static_cast<unsigned char>(s[i + 1]) & 0x3F) << 6) |
                    (static_cast<unsigned char>(s[i + 2]) & 0x3F);
      if (cp < 0x800 || (cp >= 0xD800 && cp <= 0xDFFF)) return false;
      i += 3;
    } else if ((c & 0xF8) == 0xF0) {
      if (i + 3 >= s.size() || (static_cast<unsigned char>(s[i + 1]) & 0xC0) != 0x80 ||
          (static_cast<unsigned char>(s[i + 2]) & 0xC0) != 0x80 ||
          (static_cast<unsigned char>(s[i + 3]) & 0xC0) != 0x80)
        return false;
      unsigned cp = ((c & 0x07) << 18) | ((static_cast<unsigned char>(s[i + 1]) & 0x3F) << 12) |
                    ((static_cast<unsigned char>(s[i + 2]) & 0x3F) << 6) |
                    (static_cast<unsigned char>(s[i + 3]) & 0x3F);
      if (cp < 0x10000 || cp > 0x10FFFF) return false;
      i += 4;
    } else {
      return false;
    }
  }
  return true;
}

std::pair<std::string, std::string> split_stem_ext(const std::string& name) {
  auto dot = name.rfind('.');
  if (dot == std::string::npos || dot == 0 || dot + 1 >= name.size()) return {name, ""};
  auto ext = name.substr(dot);
  if (ext.size() > 32) return {name, ""};
  return {name.substr(0, dot), ext};
}

struct DirUsage {
  size_t file_count = 0;
  uint64_t bytes = 0;
};

DirUsage measure_work_dir(const fs::path& dir) {
  DirUsage usage;
  std::error_code ec;
  if (!fs::exists(dir, ec) || !fs::is_directory(dir, ec)) return usage;
  for (const auto& entry : fs::directory_iterator(dir, ec)) {
    if (ec) break;
    const auto name = entry.path().filename().string();
    if (name.empty() || name[0] == '.') continue;
    struct stat st {};
    if (lstat(entry.path().c_str(), &st) != 0 || !S_ISREG(st.st_mode)) continue;
    ++usage.file_count;
    usage.bytes += static_cast<uint64_t>(st.st_size);
  }
  return usage;
}

uint64_t measure_total_bytes(const fs::path& root) {
  uint64_t total = 0;
  std::error_code ec;
  if (!fs::exists(root, ec) || !fs::is_directory(root, ec)) return 0;
  for (const auto& work_entry : fs::directory_iterator(root, ec)) {
    if (ec) break;
    struct stat st {};
    if (lstat(work_entry.path().c_str(), &st) != 0 || !S_ISDIR(st.st_mode)) continue;
    total += measure_work_dir(work_entry.path()).bytes;
  }
  return total;
}

bool write_all(int fd, const char* data, size_t len) {
  size_t written = 0;
  while (written < len) {
    ssize_t n = write(fd, data + written, len - written);
    if (n < 0) {
      if (errno == EINTR) continue;
      return false;
    }
    written += static_cast<size_t>(n);
  }
  return true;
}

// Opens <profile_dir>/downloads step-by-step with O_NOFOLLOW so a compromised
// sandboxed browser cannot replace /profile/downloads with a symlink to a host
// directory.
int open_downloads_dir(const fs::path& profile_dir) {
  int profile_fd = open(profile_dir.c_str(), O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
  if (profile_fd < 0) return -1;
  int dl_fd = openat(profile_fd, "downloads", O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
  close(profile_fd);
  return dl_fd;
}

struct OpenedStaged {
  int fd = -1;
  uint64_t size = 0;
  std::string error;
};

// Opens and unlinks <profile_dir>/downloads/<guid> atomically with respect to
// symlinks and profile teardown.
OpenedStaged take_staged_download(const fs::path& profile_dir,
                                  const std::string& guid,
                                  uint64_t max_file_bytes) {
  if (!valid_download_guid(guid)) return {-1, 0, "invalid download guid"};
  int dl_fd = open_downloads_dir(profile_dir);
  if (dl_fd < 0) {
    return {-1, 0, std::string("cannot open staged downloads dir: ") + std::strerror(errno)};
  }
  // O_NONBLOCK prevents a hostile FIFO in /profile/downloads from stalling
  // ff_host's main loop before fstat/S_ISREG rejects it.
  int src_fd = openat(dl_fd, guid.c_str(), O_RDONLY | O_NOFOLLOW | O_CLOEXEC | O_NONBLOCK);
  // Always unlink inside the verified downloads dir (never following symlinks).
  (void)unlinkat(dl_fd, guid.c_str(), 0);
  close(dl_fd);

  if (src_fd < 0) {
    return {-1, 0, std::string("cannot open staged download: ") + std::strerror(errno)};
  }
  struct stat st {};
  if (fstat(src_fd, &st) != 0 || !S_ISREG(st.st_mode)) {
    close(src_fd);
    return {-1, 0, "staged download is not a regular file"};
  }
  const uint64_t size = static_cast<uint64_t>(st.st_size);
  if (size > max_file_bytes) {
    close(src_fd);
    return {-1, 0, "file exceeds per-file size limit"};
  }
  return {src_fd, size, ""};
}

// Takes ownership of src_fd and always closes it before returning.
WorkDownloadResult commit_work_download_fd(const fs::path& root,
                                           const std::string& work_key,
                                           int src_fd,
                                           uint64_t size,
                                           const std::string& suggested_name,
                                           const WorkFilesLimits& limits) {
  if (!valid_work_files_key(work_key)) {
    close(src_fd);
    return {false, "", "invalid work key"};
  }
  if (size > limits.max_file_bytes) {
    close(src_fd);
    return {false, "", "file exceeds per-file size limit"};
  }

  std::error_code ec;
  fs::create_directories(root, ec);
  if (ec) {
    close(src_fd);
    return {false, "", "cannot create work files root: " + ec.message()};
  }

  const fs::path work_dir = root / work_key;
  const DirUsage work_usage = measure_work_dir(work_dir);
  if (work_usage.file_count >= limits.max_files_per_work) {
    close(src_fd);
    return {false, "", "work folder reached file count limit"};
  }
  if (work_usage.bytes > limits.max_work_bytes || size > limits.max_work_bytes - work_usage.bytes) {
    close(src_fd);
    return {false, "", "work folder reached storage limit"};
  }
  const uint64_t total_usage = measure_total_bytes(root);
  if (total_usage > limits.max_total_bytes || size > limits.max_total_bytes - total_usage) {
    close(src_fd);
    return {false, "", "device work files reached storage limit"};
  }
  // Bound actual copied bytes too so a writer keeping an open fd to the
  // unlinked staged file cannot grow past quotas after fstat.
  const uint64_t copy_limit = std::min(
      {limits.max_file_bytes, limits.max_work_bytes - work_usage.bytes, limits.max_total_bytes - total_usage});

  fs::create_directories(work_dir, ec);
  if (ec) {
    close(src_fd);
    return {false, "", "cannot create work folder: " + ec.message()};
  }
  (void)chmod(work_dir.c_str(), 0700);

  const fs::path tmp_path = work_dir / (".tmp-" + uuid());
  int dst_fd = open(tmp_path.c_str(), O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0600);
  if (dst_fd < 0) {
    close(src_fd);
    return {false, "", std::string("cannot create destination temp file: ") + std::strerror(errno)};
  }

  char buf[65536];
  uint64_t copied = 0;
  bool copy_ok = true;
  while (true) {
    ssize_t n = read(src_fd, buf, sizeof(buf));
    if (n < 0) {
      if (errno == EINTR) continue;
      copy_ok = false;
      break;
    }
    if (n == 0) break;
    copied += static_cast<uint64_t>(n);
    if (copied > copy_limit) {
      copy_ok = false;
      break;
    }
    if (!write_all(dst_fd, buf, static_cast<size_t>(n))) {
      copy_ok = false;
      break;
    }
  }
  if (copy_ok && fsync(dst_fd) != 0) copy_ok = false;
  close(dst_fd);
  close(src_fd);

  if (!copy_ok) {
    unlink(tmp_path.c_str());
    return {false, "", "failed copying downloaded bytes"};
  }

  const std::string base = sanitize_download_filename(suggested_name);
  const auto [stem, ext] = split_stem_ext(base);
  std::string final_name;
  for (size_t attempt = 0; attempt <= limits.max_files_per_work + 100; ++attempt) {
    std::string candidate;
    if (attempt == 0) {
      candidate = base;
    } else {
      const std::string suffix = " (" + std::to_string(attempt) + ")";
      const size_t max_stem = 200 > suffix.size() + ext.size() ? 200 - suffix.size() - ext.size() : 1;
      candidate = utf8_prefix(stem, max_stem) + suffix + ext;
    }
    const fs::path target = work_dir / candidate;
    if (link(tmp_path.c_str(), target.c_str()) == 0) {
      final_name = candidate;
      break;
    }
    if (errno == EEXIST) continue;
    if ((errno == EPERM || errno == EOPNOTSUPP) && !fs::exists(target, ec)) {
      if (rename(tmp_path.c_str(), target.c_str()) == 0) {
        return {true, candidate, ""};
      }
    }
    unlink(tmp_path.c_str());
    return {false, "", std::string("cannot place downloaded file: ") + std::strerror(errno)};
  }

  unlink(tmp_path.c_str());
  if (final_name.empty()) return {false, "", "cannot allocate unique filename"};
  return {true, final_name, ""};
}

}  // namespace

std::string work_files_key(const std::string& source) { return sha256_hex(source); }

bool valid_work_files_key(const std::string& key) {
  return key.size() == 64 && key.find_first_not_of("0123456789abcdef") == std::string::npos;
}

bool valid_download_guid(const std::string& guid) {
  if (guid.empty() || guid.size() > 128 || guid == "." || guid == "..") return false;
  for (unsigned char c : guid) {
    if (c == '/' || c == '\\' || c < 0x20 || c == 0x7f) return false;
  }
  return true;
}

std::string work_files_title(const Json& item) {
  if (!item.is_object()) return {};
  const std::string* title = nullptr;
  if (auto card = item.find("ffWorkV1"); card != item.end() && card->is_object())
    title = non_empty_string(*card, "title");
  if (!title) {
    for (auto key : {"resolvedManifest", "inlineManifest"}) {
      auto manifest = item.find(key);
      if (manifest != item.end() && manifest->is_object() && manifest->contains("metadata") &&
          (*manifest)["metadata"].is_object()) {
        title = non_empty_string((*manifest)["metadata"], "title");
        if (title) break;
      }
    }
  }
  if (!title && item.contains("metadata") && item["metadata"].is_object())
    title = non_empty_string(item["metadata"], "title");
  if (!title) title = non_empty_string(item, "title");
  if (!title) return {};
  return utf8_prefix(trim_ascii(*title), 256);
}

std::string sanitize_download_filename(const std::string& raw) {
  size_t slash = raw.find_last_of("/\\");
  std::string_view base = slash == std::string::npos ? std::string_view(raw) : std::string_view(raw).substr(slash + 1);
  std::string cleaned;
  cleaned.reserve(base.size());
  for (unsigned char c : base) {
    if (c < 0x20 || c == 0x7f || c == '/' || c == '\\') continue;
    cleaned.push_back(static_cast<char>(c));
  }
  if (!is_valid_utf8(cleaned)) {
    std::string ascii_only;
    for (unsigned char c : cleaned)
      if (c < 0x80) ascii_only.push_back(static_cast<char>(c));
    cleaned = std::move(ascii_only);
  }
  cleaned = trim_ascii(cleaned);
  while (!cleaned.empty() && (cleaned.front() == '.' || cleaned.front() == ' ')) cleaned.erase(cleaned.begin());
  while (!cleaned.empty() && (cleaned.back() == '.' || cleaned.back() == ' ')) cleaned.pop_back();
  cleaned = trim_ascii(cleaned);
  if (cleaned.empty() || cleaned == "." || cleaned == "..") return "download";

  constexpr size_t kMaxBytes = 200;
  if (cleaned.size() > kMaxBytes) {
    auto [stem, ext] = split_stem_ext(cleaned);
    if (!ext.empty() && ext.size() < kMaxBytes) {
      stem = utf8_prefix(stem, kMaxBytes - ext.size());
      while (!stem.empty() && stem.back() == ' ') stem.pop_back();
      cleaned = stem.empty() ? ("download" + ext) : (stem + ext);
    } else {
      cleaned = utf8_prefix(cleaned, kMaxBytes);
    }
  }
  return cleaned.empty() ? "download" : cleaned;
}

void remove_staged_download(const fs::path& profile_dir, const std::string& guid) {
  if (!valid_download_guid(guid)) return;
  int dl_fd = open_downloads_dir(profile_dir);
  if (dl_fd < 0) return;
  (void)unlinkat(dl_fd, guid.c_str(), 0);
  close(dl_fd);
}

WorkDownloadResult commit_work_download(const fs::path& root,
                                        const std::string& work_key,
                                        const fs::path& profile_dir,
                                        const std::string& guid,
                                        const std::string& suggested_name,
                                        const WorkFilesLimits& limits) {
  if (!valid_work_files_key(work_key)) {
    remove_staged_download(profile_dir, guid);
    return {false, "", "invalid work key"};
  }
  auto staged = take_staged_download(profile_dir, guid, limits.max_file_bytes);
  if (staged.fd < 0) return {false, "", staged.error};
  return commit_work_download_fd(root, work_key, staged.fd, staged.size, suggested_name, limits);
}

WorkFilesCommitter::WorkFilesCommitter(fs::path root, WorkFilesLimits limits)
    : root_(std::move(root)), limits_(limits), worker_([this] { run(); }) {}

WorkFilesCommitter::~WorkFilesCommitter() {
  {
    std::lock_guard lock(mutex_);
    stopping_ = true;
  }
  cv_.notify_one();
  if (worker_.joinable()) worker_.join();
  for (auto& job : queue_) {
    if (job.src_fd >= 0) close(job.src_fd);
  }
}

bool WorkFilesCommitter::enqueue(const std::string& occurrence_id,
                                 const std::string& work_key,
                                 const fs::path& profile_dir,
                                 const std::string& guid,
                                 const std::string& suggested_name) {
  if (!valid_work_files_key(work_key)) {
    remove_staged_download(profile_dir, guid);
    return false;
  }
  auto staged = take_staged_download(profile_dir, guid, limits_.max_file_bytes);
  if (staged.fd < 0) {
    std::cerr << "work_files: refused download for " << occurrence_id << ": " << staged.error << '\n';
    return false;
  }
  {
    std::lock_guard lock(mutex_);
    if (stopping_ || queue_.size() >= 16) {
      close(staged.fd);
      std::cerr << "work_files: commit queue full for " << occurrence_id << '\n';
      return false;
    }
    queue_.push_back({staged.fd, staged.size, occurrence_id, work_key, suggested_name});
  }
  cv_.notify_one();
  return true;
}

void WorkFilesCommitter::flush() {
  std::unique_lock lock(mutex_);
  idle_cv_.wait(lock, [this] { return queue_.empty() && !busy_; });
}

void WorkFilesCommitter::run() {
  while (true) {
    Job job;
    {
      std::unique_lock lock(mutex_);
      cv_.wait(lock, [this] { return stopping_ || !queue_.empty(); });
      if (stopping_ && queue_.empty()) return;
      job = std::move(queue_.front());
      queue_.pop_front();
      busy_ = true;
    }
    const auto res = commit_work_download_fd(root_, job.work_key, job.src_fd, job.size,
                                             job.suggested_name, limits_);
    if (res.ok) {
      std::cerr << "work_files: saved " << res.filename << " for " << job.occurrence_id << '\n';
    } else {
      std::cerr << "work_files: refused download for " << job.occurrence_id << ": " << res.error << '\n';
    }
    {
      std::lock_guard lock(mutex_);
      busy_ = false;
      if (queue_.empty()) idle_cv_.notify_all();
    }
  }
}

}  // namespace ff
