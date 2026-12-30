#include "atomic_output.hpp"
#include "ff/cover_plane.hpp"
#include "ff/presentation_feedback.hpp"
#include "ff/scanout.hpp"
#include "ff/scanout_sync.hpp"
#include <EGL/egl.h>
#include <EGL/eglext.h>
#include <fcntl.h>
#include <gbm.h>
extern "C" {
#include <libseat.h>
}
#include "ff/output_timing.hpp"
#include "seat_input.hpp"
#include "kms_session.hpp"
#include <array>
#include <charconv>
#include <chrono>
#include <cstring>
#include <drm_fourcc.h>
#include <fstream>
#include <linux/dma-buf.h>
#include <sys/mman.h>
#include <sys/sysmacros.h>
#include <map>
#include <poll.h>
#include <stdexcept>
#include <string>
#include <sys/ioctl.h>
#include <sys/stat.h>
#include <unistd.h>
#include <xf86drm.h>
#include <xf86drmMode.h>

namespace ff {
namespace {
void check(bool ok, const char *what) {
  if (!ok)
    throw std::runtime_error(std::string("KMS ") + what);
}
struct Request {
  drmModeAtomicReq *req = drmModeAtomicAlloc();
  Request() { check(req != nullptr, "allocate atomic request"); }
  ~Request() { drmModeAtomicFree(req); }
};
struct FB {
  int fd;
  uint32_t id = 0;
  uint64_t inode = 0;
  int pinned = -1;
  DmaFrame dma{};
  ~FB() {
    if (id)
      drmModeRmFB(fd, id);
    if (pinned >= 0)
      close(pinned);
  }
};
// A mapped linear plane is independent of the graphics queue. Do not
// import these FBs into the client cache: each reference outside the pool
// is a hardware or capture reader and prevents writing to this slot.
struct CoverBuffer {
  std::shared_ptr<FB> fb;
  uint32_t handle = 0;
  uint64_t size = 0;
  void *map = MAP_FAILED;
  bool loading = false;
  std::string title;

  ~CoverBuffer() {
    if (map != MAP_FAILED)
      munmap(map, size);
    if (handle)
      drmModeDestroyDumbBuffer(fb->fd, handle);
  }
  bool create(int fd, int w, int h) {
    fb = std::make_shared<FB>();
    fb->fd = fd;
    uint32_t pitch = 0;
    uint64_t offset = 0;
    if (drmModeCreateDumbBuffer(fd, w, h, 32, 0, &handle, &pitch, &size) ||
        pitch % 4 || pitch < 4u * w || size < uint64_t(pitch) * h ||
        drmModeMapDumbBuffer(fd, handle, &offset) ||
        drmPrimeHandleToFD(fd, handle, DRM_CLOEXEC | DRM_RDWR, &fb->pinned))
      return false;
    map = mmap(nullptr, size, PROT_READ | PROT_WRITE, MAP_SHARED, fd, offset);
    uint32_t handles[4]{handle}, pitches[4]{pitch}, offsets[4]{};
    if (map == MAP_FAILED ||
        drmModeAddFB2(fd, w, h, DRM_FORMAT_ARGB8888, handles, pitches, offsets,
                      &fb->id, 0))
      return false;
    auto &d = fb->dma;
    d.width = w;
    d.height = h;
    d.format = DRM_FORMAT_ARGB8888;
    d.modifier = DRM_FORMAT_MOD_LINEAR;
    d.count = 1;
    d.planes[0] = {fb->pinned, pitch, 0};
    return true;
  }
  bool paint(const CoverPlane &cover) {
    pollfd fence{fb->pinned, POLLOUT, 0};
    if (fb.use_count() != 1 || poll(&fence, 1, 0) != 1 || !(fence.revents & POLLOUT))
      return false;
    auto sync = [&](uint64_t flags) {
      dma_buf_sync op{flags | DMA_BUF_SYNC_WRITE};
      int rc;
      do {
        rc = ioctl(fb->pinned, DMA_BUF_IOCTL_SYNC, &op);
      } while (rc < 0 && errno == EINTR);
      return rc == 0;
    };
    if (!sync(DMA_BUF_SYNC_START))
      return false;
    auto &d = fb->dma;
    title.clear();
    const bool painted = cover.paint({static_cast<uint32_t *>(map), size / 4},
                                     d.width, d.height, d.planes[0].stride / 4, loading);
    const bool ok = sync(DMA_BUF_SYNC_END) && painted;
    loading = ok && cover.kind == CoverPlane::Loading;
    if (ok && cover.kind == CoverPlane::Title && cover.opacity == 1)
      title = cover.title_key;
    return ok;
  }
};
struct Image {
  std::shared_ptr<FB> fb;
  std::shared_ptr<void> lease;
  bool client = false;
  int acquire = -1;
  int explicit_fd = -1;
  uint16_t alpha = 65535;
};
struct Page {
  Image art, ui;
  uint64_t serial = 0, swap = 0;
};
uint64_t now_us() {
  timespec t{};
  clock_gettime(CLOCK_MONOTONIC, &t);
  return uint64_t(t.tv_sec) * 1000000 + t.tv_nsec / 1000;
}
} // namespace
struct AtomicOutput::State {
  Raster raster;
  Range range;
  bool allow_vrr = false, applied = false, original = false;
  int64_t deadline = 0, intended = 0, begin = 0, phase = 0, retry = 0;
  std::string occurrence;
  Lead lead;
  int64_t prepared = 0;

  void capabilities() {
    if (!props.contains({crtc, "VRR_ENABLED"}))
      return;
    original = props.at({crtc, "VRR_ENABLED"}).second;
    auto capable = props[{connector, "vrr_capable"}].second;
    auto edid = drmModeGetPropertyBlob(card, props[{connector, "EDID"}].second);
    if (edid && edid->length >= 128) {
      auto b = static_cast<unsigned char *>(edid->data);
      unsigned sum = 0;
      for (int j = 0; j < 128; ++j)
        sum += b[j];
      for (int j = 54; !(sum % 256) && j <= 108; j += 18)
        if (!b[j] && !b[j + 1] && !b[j + 2] && b[j + 3] == 0xfd) {
          range.low = b[j + 5];
          range.high = b[j + 6];
        }
    }
    if (edid)
      drmModeFreePropertyBlob(edid);
    const char *link = getenv("FF_VRR_RANGE");
    allow_vrr = capable && link && range.restrict_link(link, raster.mhz()) &&
                !getenv("FF_FIXED_MHZ") && getenv("FF_VRR") &&
                !strcmp(getenv("FF_VRR"), "1");
    fprintf(stderr, "sink capable=%lu range=%d-%d original=%d allow=%d\n",
            capable, range.low, range.high, original, allow_vrr);
  }
  libseat *seat = nullptr;
  std::unique_ptr<SeatInput> input;
  int device = -1, card = -1;
  bool enabled = false, lost = false, submitted = false;
  uint32_t connector = 0, crtc = 0, primary = 0, overlay = 0, blob = 0;
  int width = 0, height = 0, panel_w = 0, panel_h = 0;
  int rotation = 0;
  KmsSession session;
  gbm_device *gbm = nullptr;
  gbm_surface *window = nullptr;
  EGLDisplay display = EGL_NO_DISPLAY;
  EGLSurface surface = EGL_NO_SURFACE;
  EGLContext context = EGL_NO_CONTEXT;
  Image candidate, prepared_ui;
  // Front, replacement, and at most one asynchronous screen capture.
  std::array<std::unique_ptr<CoverBuffer>, 3> covers{};
  bool cover_rejected = false;
  const char *writer = "none";
  int64_t cover_start = 0;
  unsigned cover_flips = 0;
  int64_t max_paint = 0, max_admission = 0, max_flip = 0;
  bool ui_rejected = false;
  uint64_t next_probe = 0;
  Page front, next, captured;
  std::future<void> capture_job;
  EGLConfig capture_config = nullptr;
  bool sync_enabled = false;
  PageProgress progress;
  int waiting_fd = -1;
  int64_t next_busy_sample = 0;
  bool busy = false;
  bool validate = false;
  std::map<std::pair<uint32_t, std::string>, std::pair<uint32_t, uint64_t>>
      props;
  // Hold one FD per cached FB so an inode cannot alias a new allocation
  // while cached. The independent client lock still governs write permission.
  struct Entry {
    DmaFrame dma;
    std::shared_ptr<FB> fb;
  };
  std::array<Entry, 8> cache{};
  unsigned cursor = 0;
  void load(uint32_t object, uint32_t type) {
    auto list = drmModeObjectGetProperties(card, object, type);
    check(list, "properties");
    for (unsigned i = 0; i < list->count_props; i++) {
      auto p = drmModeGetProperty(card, list->props[i]);
      if (!p)
        continue;
      props[{object, p->name}] = {p->prop_id, list->prop_values[i]};
      drmModeFreeProperty(p);
    }
    drmModeFreeObjectProperties(list);
  }
  void put(Request &r, uint32_t obj, const char *key, uint64_t value) {
    auto id = props.at({obj, key}).first;
    check(drmModeAtomicAddProperty(r.req, obj, id, value) >= 0, key);
  }
  void plane(Request &r, uint32_t id, const Image &image) {
    if (!id)
      return;
    if (id == overlay && props.contains({id, "alpha"}))
      put(r, id, "alpha", image.alpha);
    put(r, id, "FB_ID", image.fb ? image.fb->id : 0);
    put(r, id, "CRTC_ID", image.fb ? crtc : 0);
    if (!image.fb)
      return;
    put(r, id, "SRC_X", 0);
    put(r, id, "SRC_Y", 0);
    put(r, id, "SRC_W", width << 16);
    put(r, id, "SRC_H", height << 16);
    put(r, id, "CRTC_X", 0);
    put(r, id, "CRTC_Y", 0);
    put(r, id, "CRTC_W", panel_w);
    put(r, id, "CRTC_H", panel_h);
    if (rotation || props.contains({id, "rotation"}))
      put(r, id, "rotation", DRM_MODE_ROTATE_0 << (rotation / 90));
  }
  int commit(const Page &p, bool test) {
    Request r;
    unsigned flags = test ? DRM_MODE_ATOMIC_TEST_ONLY
                          : DRM_MODE_ATOMIC_NONBLOCK | DRM_MODE_PAGE_FLIP_EVENT;
    if (!front.art.fb) {
      put(r, connector, "CRTC_ID", crtc);
      put(r, crtc, "MODE_ID", blob);
      put(r, crtc, "ACTIVE", 1);
      flags |= DRM_MODE_ATOMIC_ALLOW_MODESET;
    }
    plane(r, primary, p.art);
    plane(r, overlay, p.ui);
    bool variable = allow_vrr && range.eligible(mono_ns());
    if (props.contains({crtc, "VRR_ENABLED"}))
      put(r, crtc, "VRR_ENABLED", variable);
    int fence = -1;
    if (!test && p.art.explicit_fd >= 0) {
      put(r, primary, "IN_FENCE_FD", p.art.explicit_fd);
    } else if (!test && p.art.acquire >= 0 &&
               props.contains({primary, "IN_FENCE_FD"})) {
      dma_buf_export_sync_file f{DMA_BUF_SYNC_READ, -1};
      if (!ioctl(p.art.acquire, DMA_BUF_IOCTL_EXPORT_SYNC_FILE, &f)) {
        fence = f.fd;
        put(r, primary, "IN_FENCE_FD", fence);
      }
    }
    auto enter = now_us();
    int rc = drmModeAtomicCommit(card, r.req, flags, this);
    int error = errno;
    if (fence >= 0)
      close(fence);
    if (!test && !rc)
      applied = variable;
    if (getenv("FF_KMS_TRACE") && !test)
      fprintf(stderr, "ioctl enter=%lu return=%lu vrr=%d fence=%d target=%ld\n",
              enter, now_us(), variable, fence >= 0 || p.art.explicit_fd >= 0,
              intended);
    if (rc && variable && error != EBUSY) {
      allow_vrr = false;
      fprintf(stderr, "vrr fallback errno=%d\n", error);
      return commit(p, test);
    }
    errno = error;
    if (getenv("FF_KMS_TRACE")) {
      int saved = errno;
      fprintf(stderr,
              "atomic test=%d primary=%u fb=%u ui=%u inode=%lu us=%lu rc=%d\n",
              test, primary, p.art.fb->id, p.ui.fb ? overlay : 0,
              p.art.fb->inode, now_us(), rc);
      errno = saved;
    }
    return rc;
  }
  void open(const char *path) {
    static const libseat_seat_listener listener = {
        [](libseat *, void *data) {
          static_cast<State *>(data)->enabled = true;
        },
        [](libseat *s, void *data) {
          static_cast<State *>(data)->lost = true;
          libseat_disable_seat(s);
        }};
    seat = libseat_open_seat(&listener, this);
    check(seat, "seat");
    if (!enabled)
      libseat_dispatch(seat, 2000);
    check(enabled && !lost, "inactive session");
    device = libseat_open_device(seat, path, &card);
    check(device >= 0 && drmIsMaster(card) &&
              !drmSetClientCap(card, DRM_CLIENT_CAP_ATOMIC, 1),
          "master");
    uint64_t mono = 0;
    check(!drmGetCap(card, DRM_CAP_TIMESTAMP_MONOTONIC, &mono) && mono,
          "clock");
    int request = 60000;
    if (const char *fixed = getenv("FF_FIXED_MHZ")) {
      const auto end = fixed + strlen(fixed);
      const auto parsed = std::from_chars(fixed, end, request);
      check(parsed.ec == std::errc{} && parsed.ptr == end && request > 0,
            "invalid fixed refresh in millihertz");
    }
    auto res = drmModeGetResources(card);
    check(res, "resources");
    unsigned mask = 0;
    for (int i = 0; i < res->count_connectors && !connector; i++) {
      auto c = drmModeGetConnector(card, res->connectors[i]);
      if (!c)
        continue;
      if (c->connection == DRM_MODE_CONNECTED) {
        for (int j = 0; j < c->count_encoders; j++) {
          auto e = drmModeGetEncoder(card, c->encoders[j]);
          if (e) {
            mask |= e->possible_crtcs;
            drmModeFreeEncoder(e);
          }
        }
        panel_w = panel_h = 0;
        for (int j = 0; j < c->count_modes; ++j) {
          const auto &mode = c->modes[j];
          if (mode.type & DRM_MODE_TYPE_PREFERRED) {
            panel_w = mode.hdisplay;
            panel_h = mode.vdisplay;
            break;
          }
        }
        for (int j = 0; j < c->count_modes; j++) {
          auto &m = c->modes[j];
          if (panel_w && m.hdisplay == panel_w && m.vdisplay == panel_h &&
              !(m.flags & DRM_MODE_FLAG_INTERLACE) && m.htotal && m.vtotal &&
              m.clock && m.vscan <= 1 && !(m.flags & DRM_MODE_FLAG_DBLSCAN) &&
              std::abs(Raster{int64_t(m.htotal) * m.vtotal, m.clock}.mhz() -
                       request) <= 5) {
            raster = {int64_t(m.htotal) * m.vtotal, m.clock};
            setenv("FF_ACTIVE_MHZ", std::to_string(raster.mhz()).c_str(), 1);
            fprintf(stderr, "active mhz=%ld period=%ld\n", raster.mhz(),
                    raster.interval());
            connector = c->connector_id;
            check(!drmModeCreatePropertyBlob(card, &m, sizeof m, &blob),
                  "mode blob");
            break;
          }
        }
        if (!connector)
          mask = 0;
      }
      drmModeFreeConnector(c);
    }
    check(connector && mask, "requested native mode unavailable");
    unsigned index = __builtin_ctz(mask);
    check(index < unsigned(res->count_crtcs), "CRTC");
    crtc = res->crtcs[index];
    drmModeFreeResources(res);
    load(connector, DRM_MODE_OBJECT_CONNECTOR);
    load(crtc, DRM_MODE_OBJECT_CRTC);
    capabilities();
    auto planes = drmModeGetPlaneResources(card);
    check(planes, "planes");
    for (unsigned i = 0; i < planes->count_planes; i++) {
      auto p = drmModeGetPlane(card, planes->planes[i]);
      if (!p)
        continue;
      if (p->possible_crtcs & (1u << index)) {
        auto id = p->plane_id;
        load(id, DRM_MODE_OBJECT_PLANE);
        auto kind = props.at({id, "type"}).second;
        if (kind == DRM_PLANE_TYPE_PRIMARY)
          primary = id;
        if (kind == DRM_PLANE_TYPE_OVERLAY && !overlay &&
            props.contains({id, "rotation"}))
          for (unsigned j = 0; j < p->count_formats; j++)
            if (p->formats[j] == DRM_FORMAT_ARGB8888)
              overlay = id;
      }
      drmModeFreePlane(p);
    }
    drmModeFreePlaneResources(planes);
    check(primary, "primary");
    sync_enabled = props.contains({primary, "IN_FENCE_FD"});
    const char *saved = getenv("FF_KMS_ROTATION");
    rotation = saved ? panel_degrees(saved)
                     : (panel_layout(panel_w, panel_h, getenv("FF_KMS_LANDSCAPE")).rotated ? 90 : 0);
    auto layout = oriented_panel(panel_w, panel_h, rotation);
    width = layout.width;
    height = layout.height;
    fprintf(stderr, "sink native=%dx%d logical=%dx%d rotated=%d degrees=%d\n",
            panel_w, panel_h, width, height, layout.rotated, rotation);
    input = std::make_unique<SeatInput>(seat, rotation, panel_w, panel_h);
    gbm = gbm_create_device(card);
    check(gbm, "GBM");
    display = eglGetPlatformDisplay(EGL_PLATFORM_GBM_KHR, gbm, nullptr);
    check(eglInitialize(display, nullptr, nullptr), "EGL");
    EGLint attr[] = {EGL_SURFACE_TYPE,
                     EGL_WINDOW_BIT,
                     EGL_RENDERABLE_TYPE,
                     EGL_OPENGL_ES3_BIT,
                     EGL_ALPHA_SIZE,
                     8,
                     EGL_NONE};
    EGLConfig chosen = nullptr;
    EGLint count = 0;
    check(eglChooseConfig(display, attr, nullptr, 0, &count) && count > 0,
          "config count");
    std::vector<EGLConfig> configs(count);
    check(eglChooseConfig(display, attr, configs.data(), count, &count), "configs");
    // Only pixel-aligned textured rectangles reach this window. EGL sizes
    // are minima. The last ARGB match can allocate multisample color and
    // depth/stencil for the whole output, independently of the client.
    auto attribute = [&](EGLConfig config, EGLint key) {
      EGLint value = 0;
      check(eglGetConfigAttrib(display, config, key, &value), "config attribute");
      return value;
    };
    auto cost = [&](EGLConfig config) {
      return std::pair{attribute(config, EGL_SAMPLES),
                       attribute(config, EGL_DEPTH_SIZE) +
                           attribute(config, EGL_STENCIL_SIZE)};
    };
    for (int i = 0; i < count; ++i) {
      auto config = configs[i];
      if (attribute(config, EGL_NATIVE_VISUAL_ID) == GBM_FORMAT_ARGB8888 &&
          (!chosen || cost(config) < cost(chosen)))
        chosen = config;
    }
    check(chosen, "ARGB");
    fprintf(stderr, "KMS window samples=%d depth=%d stencil=%d\n",
            attribute(chosen, EGL_SAMPLES), attribute(chosen, EGL_DEPTH_SIZE),
            attribute(chosen, EGL_STENCIL_SIZE));
    capture_config = chosen;
    window = gbm_surface_create(gbm, width, height, GBM_FORMAT_ARGB8888,
                                GBM_BO_USE_SCANOUT | GBM_BO_USE_RENDERING);
    check(window, "swapchain");
    surface = eglCreatePlatformWindowSurface(display, chosen, window, nullptr);
    EGLint ctx[] = {EGL_CONTEXT_CLIENT_VERSION, 3, EGL_NONE};
    eglBindAPI(EGL_OPENGL_ES_API);
    context = eglCreateContext(display, chosen, EGL_NO_CONTEXT, ctx);
    check(context && surface, "context");
  }
  std::shared_ptr<FB> import(const DmaFrame &d) {
    if (d.width != width || d.height != height || d.count != 1 ||
        d.planes[0].offset > UINT32_MAX)
      return {};
    struct stat st{};
    if (fstat(d.planes[0].fd, &st))
      return {};
    for (auto &e : cache) {
      if (e.fb && e.fb->inode == st.st_ino && e.dma.format == d.format &&
          e.dma.modifier == d.modifier &&
          e.dma.planes[0].stride == d.planes[0].stride &&
          e.dma.planes[0].offset == d.planes[0].offset)
        return e.fb;
    }
    gbm_import_fd_modifier_data desc{};
    desc.width = width;
    desc.height = height;
    desc.format = d.format;
    desc.num_fds = 1;
    desc.fds[0] = d.planes[0].fd;
    desc.strides[0] = d.planes[0].stride;
    desc.offsets[0] = d.planes[0].offset;
    desc.modifier = d.modifier;
    gbm_import_fd_data plain{desc.fds[0], unsigned(width), unsigned(height),
                             d.planes[0].stride, d.format};
    bool implicit = d.modifier == DRM_FORMAT_MOD_INVALID;
    if (implicit && desc.offsets[0])
      return {};
    auto bo = implicit ? gbm_bo_import(gbm, GBM_BO_IMPORT_FD, &plain,
                                       GBM_BO_USE_SCANOUT)
                       : gbm_bo_import(gbm, GBM_BO_IMPORT_FD_MODIFIER, &desc,
                                       GBM_BO_USE_SCANOUT);
    if (!bo)
      return {};
    uint32_t handles[4] = {gbm_bo_get_handle(bo).u32},
             pitch[4] = {d.planes[0].stride},
             offset[4] = {uint32_t(d.planes[0].offset)};
    uint64_t mod[4] = {implicit ? 0 : d.modifier};
    auto fb = std::make_shared<FB>();
    fb->fd = card;
    fb->inode = st.st_ino;
    int rc = drmModeAddFB2WithModifiers(card, width, height, d.format, handles,
                                        pitch, offset, mod, &fb->id,
                                        implicit ? 0 : DRM_MODE_FB_MODIFIERS);
    gbm_bo_destroy(bo);
    if (getenv("FF_KMS_TRACE"))
      fprintf(
          stderr,
          "kms import inode=%lu fmt=%x stride=%u modifier=%lx fb=%u rc=%d\n",
          st.st_ino, d.format, pitch[0], d.modifier, fb->id, rc);
    if (rc)
      return {};
    fb->pinned = fcntl(d.planes[0].fd, F_DUPFD_CLOEXEC, 3);
    if (fb->pinned < 0)
      return {};
    fb->dma = d;
    fb->dma.planes[0].fd = fb->pinned;
    cache[cursor++ % cache.size()] = {d, fb};
    return fb;
  }
  Image rendered() {
    check(eglSwapBuffers(display, surface), "render");
    auto bo = gbm_surface_lock_front_buffer(window);
    check(bo, "lock");
    Image image;
    image.lease = std::shared_ptr<void>(bo, [this](void *b) {
      gbm_surface_release_buffer(window, static_cast<gbm_bo *>(b));
    });
    DmaFrame d{};
    d.width = width;
    d.height = height;
    d.count = gbm_bo_get_plane_count(bo);
    d.format = gbm_bo_get_format(bo);
    d.modifier = gbm_bo_get_modifier(bo);
    d.planes[0] = {gbm_bo_get_fd(bo), gbm_bo_get_stride(bo),
                   gbm_bo_get_offset(bo, 0)};
    image.fb = import(d);
    close(d.planes[0].fd);
    check(bool(image.fb), "render target import");
    return image;
  }
  uint64_t flip = 0;
  uint32_t seq = 0;
  void pump(PresentationFeedback &feedback) {
    check(libseat_dispatch(seat, 0) >= 0 && !lost, "seat revoked");
    if (now_us() >= next_probe) {
      next_probe = now_us() + 1000000;
      session.check_rotation();
      auto output = drmModeGetConnectorCurrent(card, connector);
      bool connected = output && output->connection == DRM_MODE_CONNECTED;
      if (output) {
        for (int i = 0; i < output->count_props; ++i) {
          for (const char *key : {"EDID", "link-status"}) {
            auto property = props.find({connector, key});
            if (property != props.end() && output->props[i] == property->second.first &&
                output->prop_values[i] != property->second.second)
              connected = false;
          }
        }
        drmModeFreeConnector(output);
      }
      check(connected, "output disconnected");
    }
    pollfd event{card, POLLIN, 0};
    if (poll(&event, 1, 0) > 0) {
      drmEventContext ctx{};
      ctx.version = 4;
      ctx.page_flip_handler = [](int, unsigned s, unsigned sec, unsigned us,
                                 void *ptr) {
        auto self = static_cast<State *>(ptr);
        self->seq = s;
        self->flip = uint64_t(sec) * 1000000 + us;
      };
      check(!drmHandleEvent(card, &ctx), "event");
    }
    if (flip) {
      check(submitted, "unexpected flip");
      if (cover_start) {
        ++cover_flips;
        max_paint = std::max(max_paint, progress.queued - cover_start);
        max_admission = std::max(max_admission, progress.accepted - progress.queued);
        max_flip = std::max(max_flip, int64_t(flip * 1000) - progress.accepted);
        cover_start = 0;
      } else if (cover_flips) {
        fprintf(stderr, "KMS cover flips=%u max_paint_us=%ld max_admit_us=%ld max_flip_us=%ld\n",
                cover_flips, max_paint / 1000, max_admission / 1000, max_flip / 1000);
        // Retire the temporary linear buffers when ordinary scanout
        // resumes. A capture still owns its FB and exported descriptor.
        covers = {};
        cover_flips = 0;
        max_paint = max_admission = max_flip = 0;
      }
      auto old = front.art.fb ? front.art.fb->id : 0;
      front = std::move(next);
      if (!old)
        session.online(panel_w, panel_h, rotation, raster.mhz());
      next = {};
      submitted = false;
      feedback.hardware(front.serial, front.swap, flip * 1000, front.art.client,
                        applied ? 0 : raster.interval(), seq);
      phase = flip * 1000;
      if (intended) {
        if (getenv("FF_KMS_TRACE"))
          fprintf(stderr, "movie target=%ld physical=%ld lead=%ld\n", intended,
                  phase, lead.ns);
        lead.observe(prepared, phase > intended + raster.interval() / 2,
                     raster.interval());
        intended = 0;
      }
      if (getenv("FF_KMS_TRACE"))
        fprintf(stderr,
                "kms flip seq=%u us=%lu serial=%lu swap=%lu fb=%u inode=%lu "
                "client=%d ui=%u retired=%u age=%lu vrr=%d explicit=%d\n",
                seq, flip, front.serial, front.swap, front.art.fb->id,
                front.art.fb->inode, front.art.client,
                front.ui.fb ? front.ui.fb->id : 0, old,
                uint64_t((mono_ns() - progress.queued) / 1000),
                applied, front.art.explicit_fd >= 0);
      flip = 0;
    }
    if (!next.art.fb) {
      if (!applied || range.eligible(mono_ns()))
        retry = 0;
      else if (mono_ns() >= retry) {
        Request idle;
        put(idle, crtc, "VRR_ENABLED", 0);
        int rc = drmModeAtomicCommit(card, idle.req, DRM_MODE_ATOMIC_NONBLOCK,
                                     nullptr);
        if (!rc) {
          applied = false;
          range.reset();
          retry = 0;
        } else if (errno == EBUSY)
          retry = mono_ns() + raster.interval();
        else
          check(false, "VRR idle exit");
      }
      return;
    }
    auto timeout = [&](const char *stage) {
      if (!progress.expired(mono_ns()))
        return;
      fprintf(stderr, "KMS timeout stage=%s fb=%u ui=%u swap=%lu\n", stage,
              next.art.fb->id, next.ui.fb ? next.ui.fb->id : 0, next.swap);
      check(false, stage);
    };
    if (submitted) {
      if (progress.expired(mono_ns())) {
        pollfd f{next.art.fb->pinned, POLLIN, 0};
        poll(&f, 1, 0);
        fprintf(stderr, "KMS late client=%d explicit=%d ready=%d cover=%d busy=%d\n",
                next.art.client, next.art.explicit_fd >= 0, f.revents,
                cover_start != 0, int(busy));
      }
      timeout("page flip");
      return;
    }
    if (mono_ns() < retry)
      return;
    retry = 0;
    // The browser validated its explicit point before latching. The GBM
    // overlay has its own writer even when the primary is already ready.
    // Wake on the blocked plane only. Watching the ready primary spins.
    waiting_fd = -1;
    for (auto image : {&next.art, &next.ui}) {
      if (!image->fb || image->explicit_fd >= 0)
        continue;
      pollfd f{image->acquire, POLLIN, 0};
      int result;
      do {
        result = poll(&f, 1, 0);
      } while (result < 0 && errno == EINTR);
      if (!result) {
        waiting_fd = f.fd;
        writer = image == &next.art ? "primary" : "overlay";
        timeout(image == &next.art ? "primary writer" : "overlay writer");
        return;
      }
      check(result > 0 && (f.revents & POLLIN), "acquire");
    }
    if (begin) {
      prepared = mono_ns() - begin;
      begin = 0;
    }
    if (intended && mono_ns() < intended - raster.interval() + 300000) {
      retry = intended - raster.interval() + 300000;
      return;
    }
    // Never submit a failed test. Keep the immutable page and its leases
    // for a bounded retry without redrawing, or reporting a presentation.
    if (validate)
      validate = commit(next, true) != 0;
    if (validate || commit(next, false)) {
      const int error = errno;
      if (error == EBUSY || error == EINTR || error == EAGAIN ||
          error == ENOMEM) {
        timeout(validate ? "atomic test retry" : "atomic commit retry");
        retry = mono_ns() + raster.interval() / 2;
        return;
      }
      fprintf(stderr, "KMS rejected test=%d errno=%d fb=%u\n", validate, error,
              next.art.fb->id);
      check(false, validate ? "test" : "commit");
    }
    progress.accepted = mono_ns();
    if (progress.accepted - progress.queued > 1000000000LL)
      fprintf(stderr, "KMS slow admission ms=%ld swap=%lu ui=%d writer=%s client=%d cover=%d\n",
              (progress.accepted - progress.queued) / 1000000, next.swap,
              !!next.ui.fb, writer, next.art.client, cover_start != 0);
    submitted = true;
  }
  ~State() {
    // Revocation transfers control before a blocking disable is possible.
    // Exit without signalling any more client releases to the private display.
    if (lost && (front.art.fb || submitted))
      std::_Exit(1);
    if (card >= 0 && primary && !lost && (front.art.fb || submitted)) {
      Request r;
      plane(r, primary, {});
      plane(r, overlay, {});
      if (props.contains({crtc, "VRR_ENABLED"}))
        put(r, crtc, "VRR_ENABLED", original);
      put(r, crtc, "ACTIVE", 0);
      put(r, crtc, "MODE_ID", 0);
      put(r, connector, "CRTC_ID", 0);
      if (drmModeAtomicCommit(card, r.req, DRM_MODE_ATOMIC_ALLOW_MODESET,
                              nullptr))
        std::terminate(); // Do not return live leases to a producer on failed
                          // disable.
    }
    if (capture_job.valid())
      capture_job.wait();
    captured = {};
    prepared_ui = {};
    candidate = {};
    front = {};
    next = {};
    covers = {};
    cache = {};
    if (display) {
      eglMakeCurrent(display, EGL_NO_SURFACE, EGL_NO_SURFACE, EGL_NO_CONTEXT);
      if (surface)
        eglDestroySurface(display, surface);
      if (context)
        eglDestroyContext(display, context);
      eglTerminate(display);
    }
    if (window)
      gbm_surface_destroy(window);
    if (gbm)
      gbm_device_destroy(gbm);
    if (blob)
      drmModeDestroyPropertyBlob(card, blob);
    input.reset();
    if (device >= 0)
      libseat_close_device(seat, device);
    if (card >= 0)
      close(card);
    if (seat)
      libseat_close_seat(seat);
  }
};
AtomicOutput::AtomicOutput(const char *card, int &w, int &h)
    : state(std::make_unique<State>()) {
  state->open(card);
  w = state->width;
  h = state->height;
  activate();
}
AtomicOutput::~AtomicOutput() = default;
void AtomicOutput::activate() {
  check(eglMakeCurrent(state->display, state->surface, state->surface,
                       state->context),
        "current");
}
void AtomicOutput::capture(const std::function<void(
    const DmaFrame &, const DmaFrame *, uint16_t, unsigned char *)> &read) {
  auto &s = *state;
  // Only the host thread may drop producer leases. Keep the exact front
  // until the single readback worker has finished, even across replacements.
  if (s.capture_job.valid()) {
    if (s.capture_job.wait_for(std::chrono::seconds(0)) != std::future_status::ready)
      return;
    s.capture_job.get();
    s.captured = {};
  }
  int peer = s.session.accept_request();
  if (peer < 0)
    return;
  s.captured = s.front;
  try {
    s.capture_job = std::async(std::launch::async, [&s, read, peer]() {
      const auto &page = s.captured;
      KmsSession::serve(peer, s.display, s.capture_config, s.width, s.height,
                        [&](unsigned char *pixels) {
        read(page.art.fb->dma, page.ui.fb ? &page.ui.fb->dma : nullptr, page.ui.alpha, pixels);
      });
    });
  } catch (const std::system_error &) {
    close(peer);
    s.captured = {};
  }
}
void AtomicOutput::input(const std::function<void(const Json &)> &emit) {
  state->input->poll(emit);
}
bool AtomicOutput::sync_capable() const { return state->sync_enabled; }
bool AtomicOutput::gpu_saturated() {
  auto &s = *state;
  auto now = mono_ns();
  if (now >= s.next_busy_sample) {
    s.next_busy_sample = now + 100000000;
    s.busy = false;
    struct stat st{};
    if (!fstat(s.card, &st)) {
      std::ifstream metric("/sys/dev/char/" + std::to_string(major(st.st_rdev)) +
                           ":" + std::to_string(minor(st.st_rdev)) +
                           "/device/gpu_busy_percent");
      unsigned percent;
      s.busy = metric >> percent && percent >= 95 && percent <= 100;
    }
  }
  return s.busy;
}
bool AtomicOutput::available() const { return !state->next.art.fb; }
int64_t AtomicOutput::wake(std::vector<int> &fds) const {
  auto &s = *state;
  fds.insert(fds.end(), {s.card, libseat_get_fd(s.seat), s.input->fd()});
  if (!s.capture_job.valid() && s.session.fd() >= 0)
    fds.push_back(s.session.fd());
  if (s.retry)
    return s.retry;
  if (s.waiting_fd >= 0)
    fds.push_back(s.waiting_fd);
  auto wake = std::exchange(s.deadline, 0);
  if (s.applied && !s.next.art.fb) {
    auto idle = s.range.last + 100000000;
    if (!wake || idle < wake)
      wake = idle;
  }
  return wake;
}
void AtomicOutput::source(const std::string &work, int64_t ns) {
  auto &s = *state;
  if (work == s.occurrence && ns != s.range.last)
    s.range.observe(ns);
}
bool AtomicOutput::due(int64_t target, const std::string &work) {
  auto &s = *state;
  s.deadline = 0;
  if (!available())
    return false;
  s.intended = s.begin = 0;
  auto now = mono_ns();
  if (work != s.occurrence) {
    s.occurrence = work;
    s.range.reset();
    s.lead = {};
  }

  if (!target || !s.phase || std::abs(target - now) > 500000000)
    return true;
  if (now - s.phase > 2 * s.raster.interval()) {
    uint64_t n, ns;
    if (!drmCrtcGetSequence(s.card, s.crtc, &n, &ns))
      s.phase = ns;
  }
  bool variable = s.allow_vrr && s.range.eligible(now);
  // A late frame cannot be latched at a retrace that has already occurred.
  // Preserve the original media timestamp in the trace for lateness analysis.
  auto edge =
      variable ? target : s.raster.edge(s.phase, std::max(target, now + 1));
  if (getenv("FF_KMS_TRACE"))
    fprintf(stderr, "source target=%ld edge=%ld now=%ld\n", target, edge, now);
  if (target <= now) {
    s.intended = edge;
    s.begin = now;
    return true;
  }
  if (edge - now > s.lead.ns) {
    s.deadline = edge - s.lead.ns;
    return false;
  }
  s.intended = edge;
  s.begin = now;
  return true;
}
int64_t AtomicOutput::period() const { return state->raster.interval(); }
int AtomicOutput::fd() const { return state->card; }
void AtomicOutput::dispatch(PresentationFeedback &feedback) {
  state->pump(feedback);
}
bool AtomicOutput::prepare(const Surface &surface, bool ui) {
  auto &s = *state;
  if ((ui && (!s.overlay || s.ui_rejected)) ||
      !native_scanout(surface, s.width, s.height))
    return false;
  auto fb = s.import(surface.dma);
  if (!fb)
    return false;
  Image candidate{fb, surface.producer_buffer, surface.client,
                  surface.dma.planes[0].fd};
  if (auto use = browser_use(candidate.lease))
    candidate.explicit_fd = use->acquire;
  Page test{};
  test.art = candidate;
  if (s.commit(test, true))
    return false;
  s.candidate = candidate;
  return true;
}
bool AtomicOutput::prepare_cover(const Surface &art, const CoverPlane &cover) {
  auto &s = *state;
  const auto start = mono_ns();
  if (s.cover_rejected || !prepare(art, true))
    return false;
  // The card is immutable throughout its fade. Change only plane alpha
  // when supported, including on a page retained by a capture reader.
  auto pixels = cover;
  uint16_t alpha = 65535;
  if (cover.kind == CoverPlane::Title && cover.art_opacity == 1 &&
      s.props.contains({s.overlay, "alpha"})) {
    pixels.opacity = 1;
    alpha = std::lround(cover.opacity * 65535);
  }
  std::shared_ptr<FB> existing;
  if (pixels.opacity == 1 && !pixels.title_key.empty())
    for (auto &slot : s.covers)
      if (slot && slot->title == pixels.title_key)
        existing = slot->fb;
  for (auto &slot : s.covers) {
    if (existing && (!slot || existing != slot->fb))
      continue;
    if (!slot) {
      slot = std::make_unique<CoverBuffer>();
      if (!slot->create(s.card, s.width, s.height)) {
        slot.reset();
        s.cover_rejected = true;
        fprintf(stderr, "kms fallback=cover-allocation errno=%d\n", errno);
        break;
      }
    }
    if (!existing && !slot->paint(pixels))
      continue;
    Page test{};
    test.art = s.candidate;
    test.ui.fb = slot->fb;
    test.ui.alpha = alpha;
    if (!s.commit(test, true)) {
      s.cover_start = start;
      s.prepared_ui = std::move(test.ui);
      return true;
    }
    s.cover_rejected = errno == EINVAL || errno == EOPNOTSUPP;
    fprintf(stderr, "kms fallback=cover-test errno=%d\n", errno);
    break;
  }
  s.candidate = {};
  return false;
}
bool AtomicOutput::finish_overlay() {
  auto &s = *state;
  Page test{};
  test.art = s.candidate;
  test.ui = s.rendered();
  if (s.commit(test, true)) {
    // The primary alone passed. Keep the front page and retry this same
    // capture through composition, without advancing the producer.
    s.candidate = {};
    s.ui_rejected = true;
    fprintf(stderr, "kms fallback=combined-test errno=%d\n", errno);
    return false;
  }
  s.prepared_ui = std::move(test.ui);
  return true;
}
void AtomicOutput::submit(uint64_t serial, uint64_t swap, bool ui) {
  auto &s = *state;
  check(available(), "backpressure");
  Page page{};
  if (s.candidate.fb) {
    page.art = std::move(s.candidate);
    s.candidate = {};
    if (ui) {
      check(bool(s.prepared_ui.fb), "overlay");
      page.ui = std::move(s.prepared_ui);
    }
  } else
    page.art = s.rendered();
  page.serial = serial;
  page.swap = swap;
  if (page.art.acquire < 0)
    page.art.acquire = page.art.fb->pinned;
  if (page.ui.fb)
    page.ui.acquire = page.ui.fb->pinned;
  s.validate = !page.art.client ||
               s.applied != (s.range.eligible(mono_ns()) && s.allow_vrr);
  s.retry = 0;
  s.next = std::move(page);
  s.writer = "none";
  s.progress = {mono_ns()};
}
} // namespace ff
