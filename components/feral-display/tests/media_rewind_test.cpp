// The real libmpv against a server that ignores Range, as arweave.net does:
// a work plays again whether or not the demuxer still holds its start.
#include "ff/media_rewind.hpp"
#include <arpa/inet.h>
#include <netinet/in.h>
#include <sys/socket.h>
#include <unistd.h>
#include <atomic>
#include <chrono>
#include <fstream>
#include <iostream>
#include <iterator>
#include <memory>
#include <stdexcept>
#include <thread>

namespace {
void check(bool value, const std::string& reason) { if (!value) throw std::runtime_error(reason); }
std::atomic_int requests{0};
// The process ends with the server running.
// Under /cut it sends only the index of the video, as a whole reply.
int serve(std::string video, size_t index) {
  const int listener = socket(AF_INET, SOCK_STREAM, 0);
  sockaddr_in address{};
  address.sin_family = AF_INET;
  address.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
  socklen_t size = sizeof(address);
  check(listener >= 0 && bind(listener, reinterpret_cast<sockaddr*>(&address), size) == 0 && listen(listener, 16) == 0 &&
            getsockname(listener, reinterpret_cast<sockaddr*>(&address), &size) == 0,
        "Cannot serve fixtures");
  std::thread([listener, index, video = std::move(video)] {
    while (true) {
      const int client = accept(listener, nullptr, nullptr);
      if (client < 0) continue;
      ++requests;
      std::thread([client, index, &video] {
        std::string request;
        char buffer[4096];
        for (ssize_t n; request.find("\r\n\r\n") == std::string::npos && (n = read(client, buffer, sizeof(buffer))) > 0;) request.append(buffer, n);
        const auto body = request.starts_with("GET /cut") ? video.substr(0, index) : video;
        const auto reply = "HTTP/1.1 200 OK\r\nContent-Type: video/mp4\r\nContent-Length: " + std::to_string(body.size()) +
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
// Plays to the end three times and returns how often the source was loaded.
int plays(const std::string& url, const char* back_buffer) {
  requests = 0;
  std::unique_ptr<mpv_handle, decltype(&mpv_terminate_destroy)> player(mpv_create(), mpv_terminate_destroy);
  check(player != nullptr, "Create libmpv");
  for (auto [key, value] : {std::pair{"config", "no"}, {"vo", "null"}, {"ao", "null"}, {"hwdec", "no"}, {"idle", "yes"}, {"keep-open", "yes"},
                            {"keep-open-pause", "no"}, {"demuxer-max-bytes", "1KiB"}, {"demuxer-max-back-bytes", back_buffer}})
    check(mpv_set_option_string(player.get(), key, value) >= 0, key);
  check(mpv_initialize(player.get()) >= 0, "Initialize libmpv");
  for (const auto* name : {"seekable", "eof-reached"})
    check(mpv_observe_property(player.get(), 0, name, MPV_FORMAT_NODE) >= 0, name);
  ff::MediaRewind rewind;
  rewind.source(url);
  const char* words[] = {"loadfile", url.c_str(), nullptr};
  check(mpv_command_async(player.get(), 0, words) >= 0, "Load");
  int ends = 0;
  bool playing = false;
  const auto deadline = std::chrono::steady_clock::now() + std::chrono::seconds(40);
  while (std::chrono::steady_clock::now() < deadline) {
    const auto& event = *mpv_wait_event(player.get(), 0.05);
    rewind.take(player.get(), event);
    if (event.event_id == MPV_EVENT_PLAYBACK_RESTART) {
      playing = true;
      check(!rewind.reloading(), "A new first frame ends the reload");
    }
    if (event.event_id != MPV_EVENT_PROPERTY_CHANGE) continue;
    const auto& property = *static_cast<mpv_event_property*>(event.data);
    if (property.name != std::string("eof-reached") || property.format != MPV_FORMAT_NODE) continue;
    const auto& node = *static_cast<mpv_node*>(property.data);
    if (node.format != MPV_FORMAT_FLAG || !node.u.flag) continue;
    check(playing, "Each end follows a new first frame");
    check(!rewind.seekable(), "A server without Range is not seekable");
    playing = false;
    if (++ends == 3) return requests;
    rewind.start(player.get());
  }
  throw std::runtime_error("Stood still after " + std::to_string(ends) + " of 3 plays");
}
}  // namespace

int main(int argc, char** argv) {
  try {
    check(argc == 2, "Fixture path required");
    std::ifstream file(argv[1], std::ios::binary);
    const std::string video{std::istreambuf_iterator<char>(file), {}};
    const auto server = "http://127.0.0.1:" + std::to_string(serve(video, video.find("mdat") + 4)), url = server + "/video.mp4";
    const int held = plays(url, "64MiB");
    check(held == 1, "A held start is rewound without a new load, not " + std::to_string(held));
    const int lost = plays(url, "0");
    check(lost == 3, "A lost start is loaded again, not " + std::to_string(lost));
    std::string refused;
    try { plays(server + "/cut.mp4", "0"); } catch (const ff::Error& error) { refused = error.what(); }
    check(refused == "The media ended without playing" && requests == 1, "A play without a frame is an error, not a loop: " + refused);
    std::cout << "Media rewind passed\n";
    std::cout.flush();
    _exit(0);
  } catch (const std::exception& error) {
    std::cerr << error.what() << '\n';
    _exit(1);
  }
}
