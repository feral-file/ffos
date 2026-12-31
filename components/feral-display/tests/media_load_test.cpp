// The real libmpv against a loopback server: what a load is reported as.
#include "ff/media_load.hpp"
#include <arpa/inet.h>
#include <netinet/in.h>
#include <sys/socket.h>
#include <unistd.h>
#include <chrono>
#include <fstream>
#include <iterator>
#include <memory>
#include <stdexcept>
#include <thread>

namespace {
void check(bool value, const std::string& reason) { if (!value) throw std::runtime_error(reason); }
// An 8x8 red square.
constexpr unsigned char png[] = {
    0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x08, 0x00,
    0x00, 0x00, 0x08, 0x08, 0x02, 0x00, 0x00, 0x00, 0x4b, 0x6d, 0x29, 0xdc, 0x00, 0x00, 0x00, 0x12, 0x49, 0x44, 0x41, 0x54, 0x78,
    0x9c, 0x63, 0xf8, 0xcf, 0xc0, 0x80, 0x15, 0x61, 0x17, 0x1d, 0xb4, 0x12, 0x00, 0x28, 0xff, 0x3f, 0xc1, 0x6e, 0xec, 0xdf, 0x61,
    0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82};
// Every path has one fixed reply. The process ends with the server running.
int serve(std::string video) {
  const int listener = socket(AF_INET, SOCK_STREAM, 0);
  sockaddr_in address{};
  address.sin_family = AF_INET;
  address.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
  socklen_t size = sizeof(address);
  check(listener >= 0 && bind(listener, reinterpret_cast<sockaddr*>(&address), size) == 0 && listen(listener, 16) == 0 &&
            getsockname(listener, reinterpret_cast<sockaddr*>(&address), &size) == 0,
        "Cannot serve fixtures");
  std::thread([listener, video = std::move(video)] {
    while (true) {
      const int client = accept(listener, nullptr, nullptr);
      if (client < 0) continue;
      std::thread([client, video] {
        std::string request;
        char buffer[4096];
        for (ssize_t n; request.find("\r\n\r\n") == std::string::npos && (n = read(client, buffer, sizeof(buffer))) > 0;) request.append(buffer, n);
        const auto has = [&](const char* name) { return request.substr(0, request.find("\r\n")).find(name) != std::string::npos; };
        std::string status = "200 OK", type = "video/mp4", body = video;
        if (has("missing")) { status = "404 Not Found"; type = "text/html"; body = "<html>gone</html>"; }
        if (has("limited")) { status = "429 Too Many Requests"; type = "text/html"; body = "<html>slow down</html>"; }
        if (has("page")) { type = "text/html; charset=utf-8"; body = "<!doctype html><html><head><title>Login</title></head><body>portal</body></html>"; }
        if (has("image")) { type = "image/png"; body.assign(reinterpret_cast<const char*>(png), sizeof(png)); }
        if (has("junk")) body = std::string(200000, '\x5a');
        const auto reply = "HTTP/1.1 " + status + "\r\nContent-Type: " + type + "\r\nContent-Length: " + std::to_string(body.size()) +
                           "\r\nConnection: close\r\n\r\n" + body;
        for (size_t sent = 0; sent < reply.size();) {
          const auto n = send(client, reply.data() + sent, reply.size() - sent, MSG_NOSIGNAL);
          if (n <= 0) break;
          sent += n;
        }
        close(client);
      }).detach();
    }
  }).detach();
  return ntohs(address.sin_port);
}
ff::Json load(const std::string& url, bool video = true) {
  std::unique_ptr<mpv_handle, decltype(&mpv_terminate_destroy)> player(mpv_create(), mpv_terminate_destroy);
  check(player != nullptr, "Create libmpv");
  for (auto [key, value] : {std::pair{"config", "no"}, {"vo", "null"}, {"ao", "null"}, {"hwdec", "no"}, {"idle", "yes"}, {"keep-open", "yes"},
                            {"image-display-duration", "inf"}, {"vid", video ? "auto" : "no"}, {"network-timeout", "15"},
                            {"demuxer-lavf-o", "protocol_whitelist=[http,https,httpproxy,tcp,tls,crypto,data,file,fd]"}})
    check(mpv_set_option_string(player.get(), key, value) >= 0, key);
  check(mpv_initialize(player.get()) >= 0, "Initialize libmpv");
  check(mpv_request_log_messages(player.get(), ff::media_log_level) >= 0, "Read libmpv's log");
  const char* words[] = {"loadfile", url.c_str(), nullptr};
  check(mpv_command_async(player.get(), 0, words) >= 0, "Load " + url);
  ff::MediaLoad outcome;
  const auto deadline = std::chrono::steady_clock::now() + std::chrono::seconds(20);
  while (std::chrono::steady_clock::now() < deadline) {
    if (auto told = outcome.take(player.get(), *mpv_wait_event(player.get(), 0))) return *told;
    std::this_thread::sleep_for(std::chrono::microseconds(200));
  }
  throw std::runtime_error("No outcome for " + url);
}
}  // namespace

int main(int argc, char** argv) {
  try {
    check(argc == 2, "Fixture path required");
    std::ifstream file(argv[1], std::ios::binary);
    const auto base = "http://127.0.0.1:" + std::to_string(serve({std::istreambuf_iterator<char>(file), {}})) + "/";
    const auto fails = [&](const std::string& name, const std::string& stage, const std::string& code, int times) {
      for (int i = 0; i < times; ++i) {
        const auto told = load(base + name);
        check(told["event"] == "error" && told.value("stage", "") == stage && told.value("code", "") == code,
              name + ", load " + std::to_string(i + 1) + ": " + told.dump());
      }
    };
    const auto failure = load(base + "missing.mp4?token=private");
    check(failure["event"] == "error" && failure.dump().find(base) == std::string::npos &&
              failure.dump().find("private") == std::string::npos, "Media diagnostics exposed the URL");
    // Repeated, because the log lines race the end of the file.
    fails("missing.png", "detect", "404", 60);
    fails("missing.mp4", "detect", "404", 60);
    fails("limited.mp4", "", "", 5);
    fails("junk.mp4", "decode", "", 5);
    // A web page, whether libmpv goes by the name or by the bytes.
    for (const auto* name : {"page.png", "page", "page.mp4"}) fails(name, "", "", 40);
    check(load(base + "video.mp4")["event"] == "loaded", "A video loads");
    check(load(base + "video.mp4", false)["event"] == "loaded", "Sound alone loads");
    check(load(base + "image.png")["event"] == "loaded", "An image loads");
    std::cout << "Media load outcomes passed\n";
    std::cout.flush();
    _exit(0);
  } catch (const std::exception& error) {
    std::cerr << error.what() << '\n';
    _exit(1);
  }
}
