#pragma once

#include "ff/scanout.hpp"
#include <csignal>
#include <cstring>
#include <fstream>
#include <future>
#include <EGL/egl.h>
#include <stdexcept>
#include <sys/mman.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <unistd.h>

namespace ff {
// Only the systemd kiosk publishes a session. The runtime directory is
// private to the device user and is never mounted in an artwork worker.
class KmsSession {
  std::string root;
  int listener = -1;
  int rotation = 0;

public:
  ~KmsSession() {
    if (listener >= 0) {
      close(listener);
      unlink((root + "/capture.sock").c_str());
      unlink((root + "/output").c_str());
    }
  }
  int fd() const { return listener; }
  void online(int w, int h, int degrees, int64_t mhz) {
    const char *dir = getenv("FF_KMS_SESSION");
    if (!dir)
      return;
    root = dir;
    rotation = degrees;
    auto path = root + "/capture.sock";
    sockaddr_un address{};
    address.sun_family = AF_UNIX;
    if (path.size() >= sizeof(address.sun_path))
      throw std::runtime_error("KMS runtime path too long");
    memcpy(address.sun_path, path.c_str(), path.size() + 1);
    listener = socket(AF_UNIX, SOCK_SEQPACKET | SOCK_NONBLOCK | SOCK_CLOEXEC, 0);
    if (listener < 0 ||
        bind(listener, reinterpret_cast<sockaddr *>(&address), sizeof(address)) ||
        listen(listener, 1))
      throw std::runtime_error("KMS capture endpoint");

    std::ofstream file(root + "/output.new");
    file << w << ' ' << h << ' ' << rotation << ' ' << mhz << '\n';
    file.close();
    if (!file || rename((root + "/output.new").c_str(), (root + "/output").c_str()))
      throw std::runtime_error("KMS output status");
    unlink((root + "/starting").c_str());
  }
  void check_rotation() const {
    if (listener < 0)
      return;
    std::ifstream file("/home/feralfile/.state/screen-orientation");
    std::string value;
    if (!std::getline(file, value, char(0)))
      return;
    while (!value.empty() && value.back() == '\n')
      value.pop_back();
    if (panel_degrees(value) != rotation)
      std::raise(SIGTERM); // normal host teardown, systemd reopens the seat
  }

  int accept_request() const {
    if (listener < 0)
      return -1;
    return accept4(listener, nullptr, nullptr, SOCK_NONBLOCK | SOCK_CLOEXEC);
  }

  // A separate EGL context keeps capture waits off the player control loop.
  // The only descriptor given to the caller contains a copy of the pixels.
  template <class Read>
  static void serve(int peer, EGLDisplay display, EGLConfig config, int w,
                    int h, Read read) {
    EGLint attrs[] = {EGL_CONTEXT_CLIENT_VERSION, 3, EGL_NONE};
    EGLContext context = eglCreateContext(display, config, EGL_NO_CONTEXT, attrs);
    if (context && eglMakeCurrent(display, EGL_NO_SURFACE, EGL_NO_SURFACE, context)) {
      snapshot(peer, w, h, read);
      eglMakeCurrent(display, EGL_NO_SURFACE, EGL_NO_SURFACE, EGL_NO_CONTEXT);
    }
    if (context)
      eglDestroyContext(display, context);
    eglReleaseThread();
    close(peer);
  }

private:
  template <class Read> static void snapshot(int peer, int w, int h, Read read) {
    int fd = memfd_create("ff-kms-snapshot", MFD_CLOEXEC);
    if (fd >= 0 && w > 0 && h > 0 && w <= 4096 && h <= 4096 &&
        w * h <= 3840 * 2160) {
      size_t size = size_t(w) * h * 4;
      if (!ftruncate(fd, size)) {
        auto pixels = mmap(nullptr, size, PROT_WRITE | PROT_READ, MAP_SHARED, fd, 0);
        if (pixels != MAP_FAILED) {
          try {
            read(static_cast<unsigned char *>(pixels));
            send_frame(peer, fd, w, h);
          } catch (const std::exception &e) {
            fprintf(stderr, "KMS capture failed: %s\n", e.what());
          }
          munmap(pixels, size);
        }
      }
    }
    if (fd >= 0)
      close(fd);
  }

  static void send_frame(int peer, int fd, int w, int h) {
    uint32_t dimensions[] = {uint32_t(w), uint32_t(h)};
    iovec body{dimensions, sizeof(dimensions)};
    alignas(cmsghdr) char rights[CMSG_SPACE(sizeof(fd))]{};
    msghdr msg{};
    msg.msg_iov = &body;
    msg.msg_iovlen = 1;
    msg.msg_control = rights;
    msg.msg_controllen = sizeof(rights);
    auto control = CMSG_FIRSTHDR(&msg);
    control->cmsg_level = SOL_SOCKET;
    control->cmsg_type = SCM_RIGHTS;
    control->cmsg_len = CMSG_LEN(sizeof(fd));
    memcpy(CMSG_DATA(control), &fd, sizeof(fd));
    (void)sendmsg(peer, &msg, MSG_NOSIGNAL);
  }
};
} // namespace ff
