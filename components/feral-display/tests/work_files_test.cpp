#include "ff/overlay.hpp"
#include "ff/playback.hpp"
#include "ff/work_files.hpp"
#include <filesystem>
#include <fstream>
#include <iostream>
#include <stdexcept>
#include <unistd.h>

namespace {
namespace fs = std::filesystem;

void check(bool condition, const char* message) {
  if (!condition) throw std::runtime_error(message);
}

void write_bytes(const fs::path& path, const std::string& content) {
  std::ofstream out(path, std::ios::binary);
  out.write(content.data(), static_cast<std::streamsize>(content.size()));
  out.close();
  check(!out.fail(), "failed to write test fixture file");
}

std::string read_bytes(const fs::path& path) {
  std::ifstream in(path, std::ios::binary);
  return std::string(std::istreambuf_iterator<char>(in), {});
}
}  // namespace

int main() {
  const fs::path dir = fs::temp_directory_path() / ("ff-work-files-test-" + ff::uuid());
  fs::create_directories(dir);
  try {
    // 1. Work key and title extraction.
    const auto key_a = ff::work_files_key("https://example.org/work?seed=1");
    const auto key_b = ff::work_files_key("https://example.org/work?seed=2");
    check(ff::valid_work_files_key(key_a) && key_a != key_b, "work key is deterministic 64-hex sha256");
    check(!ff::valid_work_files_key("../escape") && !ff::valid_work_files_key("abc"), "invalid work keys rejected");
    check(ff::work_files_title({{"ffWorkV1", {{"title", "  Mapan Piece  "}}}, {"title", "Fallback"}}) == "Mapan Piece",
          "ffWorkV1 title takes precedence");
    check(ff::work_files_title({{"resolvedManifest", {{"metadata", {{"title", "Resolved"}}}}}}) == "Resolved",
          "resolvedManifest title extracted");
    check(ff::work_files_title({{"title", "Plain Title"}}) == "Plain Title", "top-level title fallback");

    // 2. Filename sanitization.
    check(ff::sanitize_download_filename("output-01.png") == "output-01.png", "plain filename preserved");
    check(ff::sanitize_download_filename("../../etc/passwd") == "passwd", "unix path traversal stripped");
    check(ff::sanitize_download_filename("C:\\Users\\x\\render.svg") == "render.svg", "windows path stripped");
    check(ff::sanitize_download_filename(".hidden.png") == "hidden.png", "leading dot stripped");
    check(ff::sanitize_download_filename("...") == "download", "dots-only falls back to download");
    check(ff::sanitize_download_filename("   ") == "download", "blank falls back to download");
    check(ff::sanitize_download_filename("bad\r\n\tname.png") == "badname.png", "control chars stripped");
    const std::string long_name = std::string(240, 'a') + ".png";
    const auto capped = ff::sanitize_download_filename(long_name);
    check(capped.size() <= 200 && capped.ends_with(".png"), "long filename capped while preserving extension");

    // 3. Staging commit: exact name, collision numbering, symlink rejection, quotas.
    const fs::path root = dir / "work-files";
    const fs::path profile = dir / "profile";
    const fs::path downloads = profile / "downloads";
    fs::create_directories(downloads);

    write_bytes(downloads / "dl1", "first-image");
    auto r1 = ff::commit_work_download(root, key_a, profile, "dl1", "mapan.png");
    check(r1.ok && r1.filename == "mapan.png", "first download keeps exact name");
    check(!fs::exists(downloads / "dl1"), "staged file removed after commit");
    check(read_bytes(root / key_a / "mapan.png") == "first-image", "committed bytes match");

    write_bytes(downloads / "dl2", "second-image");
    auto r2 = ff::commit_work_download(root, key_a, profile, "dl2", "mapan.png");
    check(r2.ok && r2.filename == "mapan (1).png", "duplicate name gets (1) suffix without overwriting");
    check(read_bytes(root / key_a / "mapan.png") == "first-image", "original file untouched");
    check(read_bytes(root / key_a / "mapan (1).png") == "second-image", "second file stored under unique name");

    write_bytes(downloads / "dl3", "third-image");
    auto r3 = ff::commit_work_download(root, key_a, profile, "dl3", "mapan.png");
    check(r3.ok && r3.filename == "mapan (2).png", "third duplicate gets (2) suffix");

    // Symlink file in downloads must be refused.
    write_bytes(dir / "secret.txt", "do-not-copy");
    fs::create_symlink(dir / "secret.txt", downloads / "sym");
    auto r_sym = ff::commit_work_download(root, key_a, profile, "sym", "stolen.txt");
    check(!r_sym.ok && !fs::exists(root / key_a / "stolen.txt"), "symlink staged download refused");
    check(fs::exists(dir / "secret.txt"), "symlink target untouched");

    // Symlinked /profile/downloads directory escape (F1) must be refused and target untouched.
    const fs::path evil_profile = dir / "evil-profile";
    const fs::path host_secret_dir = dir / "host-secret";
    fs::create_directories(evil_profile);
    fs::create_directories(host_secret_dir);
    write_bytes(host_secret_dir / "state.sqlite", "host-db");
    fs::create_symlink(host_secret_dir, evil_profile / "downloads");
    auto r_dir_sym = ff::commit_work_download(root, key_a, evil_profile, "state.sqlite", "exfil.sqlite");
    check(!r_dir_sym.ok && !fs::exists(root / key_a / "exfil.sqlite"), "symlinked downloads directory refused");
    check(fs::exists(host_secret_dir / "state.sqlite"), "host file outside sandbox untouched");
    ff::remove_staged_download(evil_profile, "state.sqlite");
    check(fs::exists(host_secret_dir / "state.sqlite"), "remove_staged_download refuses symlinked downloads dir");

    // Background committer (F8) commits asynchronously and survives immediate profile teardown.
    {
      ff::WorkFilesCommitter committer(root);
      const fs::path bg_profile = dir / "bg-profile";
      fs::create_directories(bg_profile / "downloads");
      write_bytes(bg_profile / "downloads" / "bg1", "async-bytes");
      check(committer.enqueue("occ-bg", key_a, bg_profile, "bg1", "async.png"), "committer accepted staged file");
      fs::remove_all(bg_profile);
      committer.flush();
      check(read_bytes(root / key_a / "async.png") == "async-bytes", "background commit completed after profile removal");
    }

    // Size limit enforcement.
    ff::WorkFilesLimits tight;
    tight.max_file_bytes = 10;
    tight.max_work_bytes = 25;
    tight.max_total_bytes = 40;
    tight.max_files_per_work = 4;
    write_bytes(downloads / "big", "0123456789ABCDEF");
    auto r_big = ff::commit_work_download(root, key_b, profile, "big", "big.bin", tight);
    check(!r_big.ok && !fs::exists(downloads / "big"), "oversized download rejected and cleaned up");

    // Global total byte quota enforcement (root already holds > 40 bytes in key_a).
    write_bytes(downloads / "global_over", "1234567890");
    auto r_global = ff::commit_work_download(root, key_b, profile, "global_over", "over.bin", tight);
    check(!r_global.ok && !fs::exists(downloads / "global_over"), "global total byte quota enforced");

    // Per-work byte quota enforcement on a clean root.
    const fs::path root2 = dir / "quota-root";
    write_bytes(downloads / "q1", "1234567890");
    check(ff::commit_work_download(root2, key_a, profile, "q1", "1.bin", tight).ok, "quota file 1 ok");
    write_bytes(downloads / "q2", "1234567890");
    check(ff::commit_work_download(root2, key_a, profile, "q2", "2.bin", tight).ok, "quota file 2 ok");
    write_bytes(downloads / "q3", "123456");
    check(!ff::commit_work_download(root2, key_a, profile, "q3", "3.bin", tight).ok, "per-work byte quota enforced");

    // 4. Playback + Overlay + Input integration.
    ff::Store store((dir / "state.sqlite").string());
    ff::Playback pb(store);
    pb.tick(1000, ff::wall_ms());
    int key_events = 0;
    pb.set_input_handler([&](const ff::Json& ev) {
      if (ev.value("kind", "") == "key") ++key_events;
    });
    pb.command("connectivity.set", {{"online", true}});
    ff::Json playlist = {
        {"dpVersion", "1.1.0"},
        {"id", "pl-wf"},
        {"items",
         {{{"id", "w1"}, {"title", "Generative Print"}, {"source", "https://example.org/w1.html"}},
          {{"id", "w2"}, {"title", "Second Work"}, {"source", "https://example.org/w2.html"}}}},
    };
    pb.command("playback.replace", {{"playlist", playlist}});
    const std::string occ1 = pb.desired()->id;
    pb.committed(occ1);
    pb.frame_ready(occ1);
    pb.presented(occ1);
    pb.composed(occ1, pb.visible()->display_revision);

    // Invalid work_files overlays are rejected.
    for (const ff::Json& bad : {
             ff::Json{{"owner", "work_files"}, {"state", "qr"}, {"fields", {{"url", "javascript:alert(1)"}}}},
             ff::Json{{"owner", "work_files"}, {"state", "qr"}, {"fields", ff::Json::object()}},
             ff::Json{{"owner", "work_files"}, {"state", "bogus"}, {"fields", ff::Json::object()}},
         }) {
      bool threw = false;
      try {
        pb.command("overlay.set", bad);
      } catch (const ff::Error&) {
        threw = true;
      }
      check(threw, "invalid work_files overlay rejected");
    }

    // Work calls window.ff1.showFiles().
    pb.work_files_request(occ1, key_a, "Generative Print", true);
    auto snap = pb.snapshot();
    check(snap["workFiles"].is_object() && snap["workFiles"]["visible"] == true &&
              snap["workFiles"]["occurrence"] == occ1 && snap["workFiles"]["workKey"] == key_a &&
              snap["workFiles"]["title"] == "Generative Print",
          "snapshot publishes workFiles request");

    // Stale occurrence overlay.set is ignored.
    pb.command("overlay.set", {{"owner", "work_files"},
                               {"state", "qr"},
                               {"fields", {{"url", "http://192.168.0.50:1111/files/tok/"},
                                           {"title", "Old"},
                                           {"occurrence", "stale-id"}}}});
    check(pb.overlay().is_null(), "stale work_files overlay ignored");

    // Unavailable state can be retried with a second showFiles() call once Wi-Fi returns (F6).
    const uint64_t seq1 = pb.snapshot()["workFiles"]["seq"].get<uint64_t>();
    pb.command("overlay.set", {{"owner", "work_files"},
                               {"state", "unavailable"},
                               {"fields", {{"title", "Generative Print"}, {"occurrence", occ1}}}});
    pb.work_files_request(occ1, key_a, "Generative Print", true);
    check(pb.snapshot()["workFiles"]["seq"].get<uint64_t>() > seq1,
          "retrying showFiles after unavailable advances seq");

    // Matching occurrence overlay.set shows the QR panel AND keeps input enabled!
    const ff::Json qr_overlay = {
        {"owner", "work_files"},
        {"state", "qr"},
        {"fields", {{"url", "http://192.168.0.50:1111/files/tok/"},
                    {"title", "Generative Print"},
                    {"occurrence", occ1}}},
    };
    pb.command("overlay.set", qr_overlay);
    check(pb.overlay().is_object() && pb.overlay()["owner"] == "work_files", "work_files overlay active");
    check(pb.allows_input(), "work_files overlay keeps input enabled so work can hideFiles()");
    const auto panel = ff::overlay_panel(qr_overlay);
    check(panel.qr == "http://192.168.0.50:1111/files/tok/" &&
              !panel.before_qr.empty() && panel.before_qr[0].markup == "Generative Print",
          "work_files overlay panel builds QR and title");

    // Dispatching a key while work_files QR is up MUST succeed.
    pb.command("input.dispatch", {{"kind", "key"}, {"occurrence", occ1}, {"usage", 41}, {"down", true}});
    check(key_events == 1, "keyboard input reaches work while work_files QR is shown");

    // Work calls window.ff1.hideFiles() -> overlay clears immediately.
    pb.work_files_request(occ1, key_a, "Generative Print", false);
    check(pb.overlay().is_null(), "hideFiles clears work_files overlay immediately");
    check(pb.snapshot()["workFiles"]["visible"] == false, "snapshot records visible=false");

    // Re-showing then switching to work 2 clears work_files state and overlay.
    pb.work_files_request(occ1, key_a, "Generative Print", true);
    pb.command("overlay.set", qr_overlay);
    check(!pb.overlay().is_null(), "re-shown work_files overlay active");
    pb.command("playback.select", {{"index", 1}});
    check(pb.overlay().is_null() && pb.snapshot()["workFiles"].is_null(),
          "selecting another work clears work_files state and overlay");

    // Setup overlay still blocks input.
    pb.command("overlay.set", {{"owner", "setup"}, {"state", "joining"}, {"fields", ff::Json::object()}});
    check(!pb.allows_input(), "setup overlay still blocks input");

    fs::remove_all(dir);
    std::cout << "Work files core, quota, sanitization, overlay and input tests passed\n";
    return 0;
  } catch (const std::exception& e) {
    fs::remove_all(dir);
    std::cerr << e.what() << '\n';
    return 1;
  }
}
