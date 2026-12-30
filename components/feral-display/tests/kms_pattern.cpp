#include "../src/atomic_output.hpp"
#include "ff/cover_plane.hpp"
#include "ff/presentation_feedback.hpp"
#include <EGL/egl.h>
#include <EGL/eglext.h>
#include <GLES3/gl3.h>
#include <array>
#include <cassert>
#include <cerrno>
#include <chrono>
#include <cstdio>
#include <cstdlib>
#include <fcntl.h>
#include <gbm.h>
#include <linux/dma-buf.h>
#include <poll.h>
#include <xf86drmMode.h>

#include <sys/ioctl.h>
#include <sys/mman.h>
#include <unistd.h>
#include <vector>

// Test-only link wrappers delay readiness and reject one combined TEST_ONLY.
// Every accepted update still goes through the kernel and real flip callback.
using Clock = std::chrono::steady_clock;
static Clock::time_point ready;
static int delayed = -1, deferred = 0;
static bool reject = false, busy = false, retry_test = false;
static int primary_fd = -1;
static bool next_overlay = false;
extern "C" int __real_poll(pollfd *, nfds_t, int);
extern "C" int __wrap_poll(pollfd *p, nfds_t n, int timeout) {
  // Once the primary is ready the next single-fd poll in this pump
  // checks the independent UI buffer.
  if (next_overlay && n == 1 && timeout == 0) {
    assert(p->fd != primary_fd);
    delayed = p->fd;
    primary_fd = -1;
    next_overlay = false;
  }
  if (n == 1 && timeout == 0 && p->fd == delayed && Clock::now() < ready) {
    ++deferred;
    return 0;
  }
  int rc = __real_poll(p, n, timeout);
  if (n == 1 && timeout == 0 && rc == 1 && p->fd == primary_fd)
    next_overlay = true;
  return rc;
}
extern "C" int __real_drmModeAtomicCommit(int, drmModeAtomicReqPtr, uint32_t,
                                          void *);
extern "C" int __wrap_drmModeAtomicCommit(int fd, drmModeAtomicReqPtr req,
                                          uint32_t flags, void *data) {
  if (busy && (flags & DRM_MODE_ATOMIC_TEST_ONLY)) {
    busy = false;
    retry_test = true;
    errno = EBUSY;
    return -EBUSY;
  }
  if (retry_test) {
    assert(flags & DRM_MODE_ATOMIC_TEST_ONLY);
    retry_test = false;
  }
  if (!(flags & DRM_MODE_ATOMIC_TEST_ONLY) && delayed >= 0)
    assert(Clock::now() >= ready);
  if (reject && (flags & DRM_MODE_ATOMIC_TEST_ONLY)) {
    reject = false;
    errno = EINVAL;
    return -EINVAL;
  }
  return __real_drmModeAtomicCommit(fd, req, flags, data);
}

using namespace ff;
static void digit(uint32_t *row, int y, int n) {
  static constexpr int mask[] = {119, 36, 93, 109, 46, 107, 123, 37, 127, 111};
  int bits = mask[n % 10];
  for (int i = 0; i < 7; i++) {
    int dy = std::array{0, 10, 10, 100, 110, 110, 200}[i];
    int dx = std::array{0, 0, 90, 0, 0, 90, 0}[i];
    bool h = i == 0 || i == 3 || i == 6;
    if ((bits & (1 << i)) && y >= dy && y < dy + (h ? 10 : 90))
      std::fill_n(row + dx, h ? 100 : 10, 0xffffffff);
  }
}
int main() {
  int w, h;
  PresentationFeedback feedback(nullptr, true);
  AtomicOutput out(getenv("FF_KMS_CARD"), w, h);
  auto display = eglGetCurrentDisplay();
  auto create =
      (PFNEGLCREATEIMAGEKHRPROC)eglGetProcAddress("eglCreateImageKHR");
  auto query = (PFNEGLEXPORTDMABUFIMAGEQUERYMESAPROC)eglGetProcAddress(
      "eglExportDMABUFImageQueryMESA");
  auto export_dma = (PFNEGLEXPORTDMABUFIMAGEMESAPROC)eglGetProcAddress(
      "eglExportDMABUFImageMESA");
  auto destroy =
      (PFNEGLDESTROYIMAGEKHRPROC)eglGetProcAddress("eglDestroyImageKHR");
  std::array<Surface, 3> images{};
  for (int i = 0; i < 3; i++) {
    std::vector<uint32_t> pixels(w * h);
    for (int y = 0; y < h; y++) {
      auto row = pixels.data() + y * w;
      for (int x = 0; x < w; x++)
        row[x] = x == 0       ? 0xff0000
                 : x == w - 1 ? 0x00ff00
                 : y == 0     ? 0x0000ff
                 : y == h - 1 ? 0xffff00
                              : (x * 255 / (w - 1) << 16) |
                                    (y * 255 / (h - 1) << 8) | (i * 70);
      for (int x = 0; x < w; x++)
        row[x] |= 0xff000000;
      digit(row + w / 2, y - h / 2, i + 1);
    }
    GLuint texture;
    glGenTextures(1, &texture);
    glBindTexture(GL_TEXTURE_2D, texture);
    glTexImage2D(GL_TEXTURE_2D, 0, GL_RGBA8, w, h, 0, GL_RGBA, GL_UNSIGNED_BYTE,
                 pixels.data());
    auto image = create(display, eglGetCurrentContext(), EGL_GL_TEXTURE_2D_KHR,
                        (EGLClientBuffer)uintptr_t(texture), nullptr);
    int fmt, count, dma, stride, offset;
    EGLuint64KHR modifier;
    assert(image && query(display, image, &fmt, &count, &modifier) &&
           count == 1);
    assert(export_dma(display, image, &dma, &stride, &offset));
    glFlush();
    auto &s = images[i];
    s.opaque = true;
    s.dma.width = w;
    s.dma.height = h;
    s.dma.count = 1;
    s.dma.format = fmt;
    s.dma.modifier = modifier;
    s.dma.planes[0] = {dma, unsigned(stride), unsigned(offset)};
    s.producer_buffer = std::shared_ptr<void>(image, [=](void *b) {
      close(dma);
      destroy(display, b);
      glDeleteTextures(1, &texture);
    });
  }
  auto bad = images.front();
  bad.dma.width--;
  assert(!out.prepare(bad, false));
  // Keep the same primary under a fading native title, then replace the
  // title with a GPU overlay. Both must pass a real atomic test.
  std::vector<uint8_t> card(size_t(w) * h * 4, 255);
  for (int y = 0; y < h; ++y)
    for (int x = 0; x < w; ++x) {
      auto p = card.data() + (size_t(y) * w + x) * 4;
      p[0] = x < w / 2 ? 255 : 0;
      p[1] = y < h / 2 ? 255 : 0;
      p[2] = x == 0 || y == 0 ? 255 : 0;
    }
  for (int i = 1; i <= 90; i++) {
    bool ui = i > 5 && i < 85;
    auto &img = images[i <= 30 ? 0 : i % 3];
    const bool cover = i >= 7 && i <= 30;
    if (cover) {
      CoverPlane title{CoverPlane::Title, card, w, h, (i - 7) / 23.f};
      title.title_key = "pattern";
      assert(out.prepare_cover(img, title));
    } else {
      assert(out.prepare(img, ui));
    }
    if (ui && !cover) {
      glDisable(GL_SCISSOR_TEST);
      glClearColor(0, 0, 0, 0);
      glClear(GL_COLOR_BUFFER_BIT);
      glEnable(GL_SCISSOR_TEST);
      for (int j = 0; j < 8; j++) {
        glScissor(40 + j * 50, 60, 50, 160);
        float a = (j + 1) / 8.f;
        glClearColor(i % 2 ? a : 0, 0, a, a);
        glClear(GL_COLOR_BUFFER_BIT);
      }
      glDisable(GL_SCISSOR_TEST);
    }
    if (i == 84) {
      reject = true;
      assert(!out.finish_overlay() && !reject && out.available());
      ui = false;
      assert(out.prepare(img, false));
    } else if (ui && !cover) {
      assert(out.finish_overlay());
    }
    if (i == 42 || i == 43) {
      deferred = 0;
      if (i == 42)
        delayed = img.dma.planes[0].fd;
      else
        primary_fd = img.dma.planes[0].fd;
      ready = Clock::now() + std::chrono::milliseconds(80);
    }
    if (i == 44)
      busy = true;
    out.submit(i <= 30 ? 1 : i, i, ui);
    while (!out.available()) {
      out.dispatch(feedback);
      pollfd p{out.fd(), POLLIN, 0};
      if (!out.available())
        poll(&p, 1, 10);
    }
    assert(feedback.outcome(i).timestamp_ns);
    assert(!busy && !retry_test);
    if (i == 42 || i == 43) {
      assert(deferred && Clock::now() >= ready);
      fprintf(stderr, "injected late %s deferrals=%d\n",
              i == 42 ? "primary" : "overlay", deferred);
      delayed = -1;
    }
  }
  fprintf(stderr, "pattern complete %dx%d\n", w, h);
}
