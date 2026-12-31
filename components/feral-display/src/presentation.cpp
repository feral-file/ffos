#include "ff/presentation.hpp"
#include "atomic_output.hpp"
#include "ff/cover_plane.hpp"
#include "ff/artwork_fade.hpp"
#include "ff/overlay.hpp"
#include "ff/pointer_ease.hpp"
#include <EGL/eglext.h>
#include <GLES2/gl2ext.h>
#include <algorithm>
#include <charconv>
#include <chrono>
#include <cmath>
#include <cstdlib>
#include <cstring>
#include <drm_fourcc.h>
#include <fcntl.h>
#include <iostream>
#include <pango/pangocairo.h>
#include <qrencode.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <time.h>

namespace ff {
namespace {
GLuint shader(GLenum type, const char* source, bool optional=false) {
  auto handle = glCreateShader(type);
  if (!handle && optional) return 0;
  require(handle, "graphics_error", "Native composition shader allocation failed");
  glShaderSource(handle, 1, &source, nullptr); glCompileShader(handle);
  GLint ok=GL_FALSE; glGetShaderiv(handle, GL_COMPILE_STATUS, &ok);
  if(!ok && optional){glDeleteShader(handle);return 0;}
  require(ok, "graphics_error", "Native composition shader failed to compile"); return handle;
}
void allocate(Surface& s, int width, int height) {
  require(width > 0 && height > 0 && width <= 16384 && height <= 16384, "graphics_error", "Invalid surface dimensions");
  if (!s.texture) glGenTextures(1, &s.texture);
  glBindTexture(GL_TEXTURE_2D, s.texture);
  if (s.width != width || s.height != height) {
    s.width = width; s.height = height;
    glTexImage2D(GL_TEXTURE_2D, 0, GL_RGBA, width, height, 0, GL_RGBA, GL_UNSIGNED_BYTE, nullptr);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MIN_FILTER, GL_LINEAR); glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MAG_FILTER, GL_LINEAR);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_WRAP_S, GL_CLAMP_TO_EDGE); glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_WRAP_T, GL_CLAMP_TO_EDGE);
  }
}

}
Presentation::Presentation(bool diagnostic_cpu, bool timing_samples, const std::string& fonts) : diagnostic_cpu_(diagnostic_cpu) {
  load_device_fonts(fonts);
  if (const auto *card = std::getenv("FF_KMS_CARD")) {
    kms_ = std::make_unique<AtomicOutput>(card, width_, height_);
    feedback_ = std::make_unique<PresentationFeedback>(nullptr, timing_samples);
  } else {
    require(SDL_Init(SDL_INIT_VIDEO | SDL_INIT_EVENTS) == 0,
            "display_unavailable", SDL_GetError());
    SDL_GL_SetAttribute(SDL_GL_CONTEXT_PROFILE_MASK, SDL_GL_CONTEXT_PROFILE_ES);
    SDL_GL_SetAttribute(SDL_GL_CONTEXT_MAJOR_VERSION, 3);
    SDL_GL_SetAttribute(SDL_GL_CONTEXT_MINOR_VERSION, 0);
    SDL_GL_SetAttribute(SDL_GL_CONTEXT_RESET_NOTIFICATION,
                        SDL_GL_CONTEXT_RESET_LOSE_CONTEXT);
    SDL_GL_SetAttribute(SDL_GL_DOUBLEBUFFER, 1);
    window_ =
        SDL_CreateWindow("Feral File", SDL_WINDOWPOS_UNDEFINED,
                         SDL_WINDOWPOS_UNDEFINED, 1280, 720,
                         SDL_WINDOW_OPENGL | SDL_WINDOW_FULLSCREEN_DESKTOP |
                             SDL_WINDOW_ALLOW_HIGHDPI);
    require(window_ != nullptr, "display_unavailable", SDL_GetError());
    context_ = SDL_GL_CreateContext(window_);
    require(context_ != nullptr, "display_unavailable", SDL_GetError());
    // Cage owns display synchronization. Waiting for its next frame callback on
    // CEF's UI thread serializes browser capture behind the previous host swap.
    // Submit without that wait; host composition remains bounded to 60 Hz.
    require(SDL_GL_SetSwapInterval(0) == 0, "graphics_error", SDL_GetError());
    SDL_GL_GetDrawableSize(window_, &width_, &height_);
    SDL_ShowCursor(SDL_DISABLE);
    feedback_ = std::make_unique<PresentationFeedback>(window_, timing_samples);
    SDL_StartTextInput();
  }
  const char* vertex = "#version 300 es\nconst vec2 p[4]=vec2[4](vec2(-1,-1),vec2(1,-1),vec2(-1,1),vec2(1,1));out vec2 uv;void main(){gl_Position=vec4(p[gl_VertexID],0,1);uv=vec2((p[gl_VertexID].x+1.)/2.,(1.-p[gl_VertexID].y)/2.);}";
  const char* fragment = "#version 300 es\nprecision mediump float;in vec2 uv;uniform sampler2D tex;uniform float opacity;out vec4 color;void main(){color=texture(tex,uv)*opacity;}";
  auto vs = shader(GL_VERTEX_SHADER, vertex), fs = shader(GL_FRAGMENT_SHADER, fragment);
  program_ = glCreateProgram();
  require(program_, "graphics_error", "Native composition program allocation failed");
  glAttachShader(program_, vs); glAttachShader(program_, fs); glLinkProgram(program_);
  if (const char* value=std::getenv("FF_NATIVE_FRAME_BUDGET"); value && std::string(value)=="1") {
    auto pass=shader(GL_FRAGMENT_SHADER,"#version 300 es\nprecision mediump float;in vec2 uv;uniform sampler2D tex;out vec4 color;void main(){color=texture(tex,uv);}",true);
    if(pass){
      passthrough_=glCreateProgram();
      if(passthrough_){
        glAttachShader(passthrough_,vs);
        glAttachShader(passthrough_,pass);
        glLinkProgram(passthrough_);
        GLint linked=GL_FALSE;
        glGetProgramiv(passthrough_,GL_LINK_STATUS,&linked);
        if(!linked){glDeleteProgram(passthrough_);passthrough_=0;}
      }
      glDeleteShader(pass);
    }
    if(const char* fd=std::getenv("FF_NATIVE_FRAME_FD")){
      int n=-1;
      auto end=fd+std::strlen(fd);
      auto parsed=std::from_chars(fd,end,n);
      int type=0;
      socklen_t size=sizeof(type);
      if(parsed.ec==std::errc{} && parsed.ptr==end && n>=3 &&
         getsockopt(n,SOL_SOCKET,SO_TYPE,&type,&size)==0 && type==SOCK_STREAM &&
         fcntl(n,F_SETFD,FD_CLOEXEC)==0) budget_fd_=n;
    }
  }
  glDeleteShader(vs); glDeleteShader(fs); GLint ok=GL_FALSE; glGetProgramiv(program_, GL_LINK_STATUS, &ok); require(ok, "graphics_error", "Composition shader link failed");
  opacity_=glGetUniformLocation(program_,"opacity");
  std::cerr << "presentation driver="
            << (kms_ ? "kms" : SDL_GetCurrentVideoDriver())
            << " renderer=" << glGetString(GL_RENDERER) << " size=" << width_
            << 'x' << height_ << '\n';
}
Presentation::~Presentation() {
  feedback_.reset();
  activate();
  glDeleteTextures(1, &ui_);
  glDeleteTextures(1, &pointer_texture_);
  if(passthrough_)glDeleteProgram(passthrough_);
  glDeleteProgram(program_);
  if (context_) SDL_GL_DeleteContext(context_); if (window_) SDL_DestroyWindow(window_); SDL_Quit();
}
bool Presentation::import_read_complete(const Surface& surface) {
  if (!surface.read_fence) return true;
  activate();
  auto status = glClientWaitSync(static_cast<GLsync>(surface.read_fence), 0, 0);
  require(status != GL_WAIT_FAILED, "graphics_error", "Imported texture read fence failed");
  return status != GL_TIMEOUT_EXPIRED;
}
void Presentation::destroy(Surface& surface) {
  activate();
  // Normal reuse has already polled the fence. During occurrence teardown
  // finish the last read before returning the buffer to its Wayland producer.
  if (surface.read_fence) {
    if (!import_read_complete(surface)) glFinish();
    glDeleteSync(static_cast<GLsync>(surface.read_fence));
  }
  if (surface.copy_fence) {
    // Teardown can precede the next poll of a non-RGB browser blit. Keep
    // the scene buffer locked until the copy completes.
    glFinish();
    glDeleteSync(static_cast<GLsync>(surface.copy_fence));
  }
  glDeleteTextures(1, &surface.texture);
  surface = {};
}
void Presentation::source(const std::string &id, int64_t ns) {
  if (kms_)
    kms_->source(id, ns);
}
int64_t Presentation::wake(std::vector<int> &fds) const {
  return kms_->wake(fds);
}
bool Presentation::sync_capable() const { return kms_ && kms_->sync_capable(); }
bool Presentation::gpu_saturated() const { return kms_ && kms_->gpu_saturated(); }
bool Presentation::admission_open() const { return !kms_ || kms_->available(); }
int64_t Presentation::period() const { return kms_->period(); }
int Presentation::wake_fd() const {
  return kms_ ? kms_->fd() : feedback_->fd();
}
void Presentation::activate() {
  if (kms_) {
    kms_->activate();
    return;
  }
  // wlroots uses EGL directly, outside SDL's cached current-context state.
  // Invalidate that cache before restoring the native UI context.
  if (eglGetCurrentContext()!=reinterpret_cast<EGLContext>(context_))
    require(SDL_GL_MakeCurrent(window_,nullptr)==0,"graphics_error",SDL_GetError());
  require(SDL_GL_MakeCurrent(window_,context_)==0,"graphics_error",SDL_GetError());
}
static GLuint import_dma_texture(const DmaFrame& info) {
  require(info.count > 0 && info.count <= 4, "graphics_error", "Invalid DMA-BUF plane count");
  auto create = reinterpret_cast<PFNEGLCREATEIMAGEKHRPROC>(eglGetProcAddress("eglCreateImageKHR"));
  auto release = reinterpret_cast<PFNEGLDESTROYIMAGEKHRPROC>(eglGetProcAddress("eglDestroyImageKHR"));
  auto bind = reinterpret_cast<PFNGLEGLIMAGETARGETTEXTURE2DOESPROC>(eglGetProcAddress("glEGLImageTargetTexture2DOES"));
  require(create && release && bind, "graphics_error", "DMA-BUF EGL import is unavailable");
  int width = info.width, height = info.height;
  auto format = info.format;
  std::vector<EGLint> attrs = {EGL_WIDTH, width, EGL_HEIGHT, height, EGL_LINUX_DRM_FOURCC_EXT, static_cast<EGLint>(format)};
  const EGLint fds[] = {EGL_DMA_BUF_PLANE0_FD_EXT, EGL_DMA_BUF_PLANE1_FD_EXT, EGL_DMA_BUF_PLANE2_FD_EXT, EGL_DMA_BUF_PLANE3_FD_EXT};
  const EGLint offsets[] = {EGL_DMA_BUF_PLANE0_OFFSET_EXT, EGL_DMA_BUF_PLANE1_OFFSET_EXT, EGL_DMA_BUF_PLANE2_OFFSET_EXT, EGL_DMA_BUF_PLANE3_OFFSET_EXT};
  const EGLint pitches[] = {EGL_DMA_BUF_PLANE0_PITCH_EXT, EGL_DMA_BUF_PLANE1_PITCH_EXT, EGL_DMA_BUF_PLANE2_PITCH_EXT, EGL_DMA_BUF_PLANE3_PITCH_EXT};
  const EGLint mods[] = {EGL_DMA_BUF_PLANE0_MODIFIER_LO_EXT, EGL_DMA_BUF_PLANE1_MODIFIER_LO_EXT, EGL_DMA_BUF_PLANE2_MODIFIER_LO_EXT, EGL_DMA_BUF_PLANE3_MODIFIER_LO_EXT};
  for (int i = 0; i < info.count; ++i) {
    // EGL/driver implicit synchronization orders this read after the producer.
    // Do not poll-and-drop: continuously busy artwork can lose every frame.
    // The GPU copy below completes before CEF reuses its borrowed buffer.
    require(info.planes[i].offset <= INT32_MAX, "graphics_error", "DMA-BUF offset exceeds EGL range");
    attrs.insert(attrs.end(), {fds[i], info.planes[i].fd, offsets[i], static_cast<EGLint>(info.planes[i].offset), pitches[i], static_cast<EGLint>(info.planes[i].stride)});
    if (info.modifier != DRM_FORMAT_MOD_INVALID) attrs.insert(attrs.end(), {mods[i], static_cast<EGLint>(info.modifier & 0xffffffff), mods[i] + 1, static_cast<EGLint>(info.modifier >> 32)});
  }
  attrs.push_back(EGL_NONE);
  auto display = eglGetCurrentDisplay(); auto image = create(display, EGL_NO_CONTEXT, EGL_LINUX_DMA_BUF_EXT, nullptr, attrs.data());
  require(image != EGL_NO_IMAGE_KHR, "graphics_error", "DMA-BUF format/modifier cannot be imported");
  GLuint imported;
  glGenTextures(1, &imported);
  glBindTexture(GL_TEXTURE_2D, imported);
  bind(GL_TEXTURE_2D, image);
  release(display, image);
  return imported;
}
void Presentation::accelerated(Surface& surface, const DmaFrame& info, std::shared_ptr<void> producer_buffer, bool direct_import) {
  activate();
  const auto started = std::chrono::steady_clock::now();
  require(!surface.copy_fence && !surface.copy_source, "graphics_error",
          "Copy already in flight");
  if (surface.producer_buffer) destroy(surface);
  int width = info.width, height = info.height;
  auto format = info.format;
  GLuint imported = import_dma_texture(info), framebuffers[2];
  // The private Wayland compositor gives us explicit ownership of RGB buffers.
  // Sample their full texture directly. CEF OSR and libmpv callback buffers
  // still require a copy before returning control to the producer.
  const bool rgb = format == DRM_FORMAT_XRGB8888 || format == DRM_FORMAT_ARGB8888 ||
                   format == DRM_FORMAT_XBGR8888 || format == DRM_FORMAT_ABGR8888;
  if (direct_import && producer_buffer && rgb && info.count == 1 && info.visible.width == 0) {
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MIN_FILTER, GL_LINEAR);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MAG_FILTER, GL_LINEAR);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_WRAP_S, GL_CLAMP_TO_EDGE);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_WRAP_T, GL_CLAMP_TO_EDGE);
    if (glGetError() != GL_NO_ERROR) {
      glDeleteTextures(1, &imported);
      throw Error("graphics_error", "Cannot sample the imported browser texture");
    }
    glDeleteTextures(1, &surface.texture);
    surface.texture = imported;
    surface.width = width;
    surface.height = height;
    surface.accelerated = true;
    surface.producer_buffer = std::move(producer_buffer);
    surface.dma = info;
    ++surface.frames;
    ++direct_imports_;
    return;
  }
  glGenFramebuffers(2, framebuffers); glBindFramebuffer(GL_READ_FRAMEBUFFER, framebuffers[0]);
  glFramebufferTexture2D(GL_READ_FRAMEBUFFER, GL_COLOR_ATTACHMENT0, GL_TEXTURE_2D, imported, 0);
  const bool source_ok = glCheckFramebufferStatus(GL_READ_FRAMEBUFFER) == GL_FRAMEBUFFER_COMPLETE;
  Bounds rect{info.visible.x,info.visible.y,info.visible.width,info.visible.height};if(rect.width<=0||rect.height<=0)rect={0,0,width,height};
  allocate(surface, rect.width, rect.height); glBindFramebuffer(GL_DRAW_FRAMEBUFFER, framebuffers[1]);
  glFramebufferTexture2D(GL_DRAW_FRAMEBUFFER, GL_COLOR_ATTACHMENT0, GL_TEXTURE_2D, surface.texture, 0);
  if (source_ok) glBlitFramebuffer(rect.x, rect.y, rect.x + rect.width, rect.y + rect.height, 0, 0, rect.width, rect.height, GL_COLOR_BUFFER_BIT, GL_NEAREST);
  // The copy and later draw use this context in command order. Protect
  // the source from producer reuse separately until the read completes.
  if (producer_buffer) {
    surface.copy_started_ns =
        std::chrono::duration_cast<std::chrono::nanoseconds>(
            started.time_since_epoch())
            .count();
    surface.copy_fence = glFenceSync(GL_SYNC_GPU_COMMANDS_COMPLETE, 0);
    if (surface.copy_fence) {
      surface.copy_source = std::move(producer_buffer);
      glFlush();
    } else {
      // Fence allocation failure must still finish the submitted read.
      glFinish();
    }
  } else {
    glFinish();
  }
  auto error = glGetError(); glBindFramebuffer(GL_FRAMEBUFFER, 0);
  glDeleteFramebuffers(2, framebuffers); glDeleteTextures(1, &imported);
  require(source_ok && error == GL_NO_ERROR, "graphics_error", "DMA-BUF GPU copy failed");
  surface.accelerated = true; ++surface.frames; ++gpu_copies_;
  auto elapsed = std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - started).count();
  copy_ms_ += elapsed; copy_timing_.add(elapsed);
}
bool Presentation::copy_ready(Surface& surface) {
  if(!surface.copy_fence) return true;
  activate();
  auto status = glClientWaitSync(static_cast<GLsync>(surface.copy_fence),0,0);
  require(status != GL_WAIT_FAILED,"graphics_error","DMA-BUF copy fence failed");
  if(status == GL_TIMEOUT_EXPIRED) return false;
  auto now = std::chrono::steady_clock::now().time_since_epoch();
  copy_fence_timing_.add((std::chrono::duration_cast<std::chrono::nanoseconds>(now).count()-surface.copy_started_ns)/1e6);
  glDeleteSync(static_cast<GLsync>(surface.copy_fence));surface.copy_fence=nullptr;
  surface.copy_source.reset();
  return true;
}
void Presentation::software(Surface& surface, const void* data, int width, int height) {
  require(diagnostic_cpu_, "acceleration_unavailable", "CEF returned CPU frames; accelerated playback is required");
  activate();
  allocate(surface, width, height);
  // CEF BGRA -> RGBA. This explicit diagnostic path is counted and never
  // silently enabled on a production device.
  std::vector<unsigned char> pixels(static_cast<size_t>(width) * height * 4);
  auto in = static_cast<const unsigned char*>(data);
  for (size_t i = 0; i < pixels.size(); i += 4) { pixels[i] = in[i+2]; pixels[i+1] = in[i+1]; pixels[i+2] = in[i]; pixels[i+3] = in[i+3]; }
  glTexSubImage2D(GL_TEXTURE_2D, 0, 0, 0, width, height, GL_RGBA, GL_UNSIGNED_BYTE, pixels.data());
  ++surface.frames; ++cpu_copies_;
}
Bounds Presentation::bounds(const Json& display) const {
  return display_bounds(display,width_,height_);
}
void Presentation::quad(GLuint texture, Bounds rect, float opacity) {
  const bool direct=passthrough_ && opacity==1.0f;
  glViewport(rect.x,height_-rect.y-rect.height,rect.width,rect.height);
  glUseProgram(direct?passthrough_:program_);
  // The sampler remains on unit zero from link time. Preserve source alpha.
  glActiveTexture(GL_TEXTURE0);
  glBindTexture(GL_TEXTURE_2D,texture);
  if(direct) ++fast_;
  else glUniform1f(opacity_,opacity);
  glDrawArrays(GL_TRIANGLE_STRIP, 0, 4);
}
void Presentation::artwork_quad(const Surface& surface, Bounds rect, float opacity) {
  if (!surface.texture && surface.producer_buffer) {
    Surface imported;
    accelerated(imported, surface.dma, surface.producer_buffer, true);
    surface.texture = imported.texture;
  }
  quad(surface.texture, rect, opacity);
  if (!surface.producer_buffer) return;
  // UI redraws and crossfades can sample a shown surface more than once.
  // Keep the fence for the most recent read in this GL command stream.
  if (surface.read_fence) glDeleteSync(static_cast<GLsync>(surface.read_fence));
  surface.read_fence = glFenceSync(GL_SYNC_GPU_COMMANDS_COMPLETE, 0);
  if (!surface.read_fence) {
    glFinish();
    throw Error("graphics_error", "Cannot fence an imported browser texture");
  }
}
static void upload_raster(GLuint& texture, const UIRaster& raster) {
  if (!texture) glGenTextures(1, &texture);
  glBindTexture(GL_TEXTURE_2D, texture);
  glTexImage2D(GL_TEXTURE_2D, 0, GL_RGBA, raster.width, raster.height, 0, GL_RGBA,
               GL_UNSIGNED_BYTE, raster.rgba.data());
  glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MIN_FILTER, GL_LINEAR);
  glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MAG_FILTER, GL_LINEAR);
}
void Presentation::pointer(double x, double y, bool button_down, bool ease) {
  pointer_position(x, y);
  // Only batched phone motion is eased. A physical pointer reports faster
  // than the display refreshes; easing it would only leave it behind the hand.
  if (!ease) { pointer_drawn_x_ = x; pointer_drawn_y_ = y; }
  pointer_active_ = SDL_GetTicks64();
  // A phone can send down and up within a single display refresh.
  if (button_down) pointer_press_until_ = pointer_active_ + 200;
}
void Presentation::draw_pointer(bool pressed) {
  const int size = std::clamp(std::min(width_, height_) / 48, 32, 64);
  if (size != pointer_size_ || pressed != pointer_texture_pressed_) {
    pointer_texture_pressed_ = pressed;
    const auto pointer = render_pointer(size, pressed);
    upload_raster(pointer_texture_, pointer.image);
    pointer_size_ = size;
    pointer_hotspot_ = pointer.hotspot;
  }
  const Bounds rect{static_cast<int>(pointer_drawn_x_) - pointer_hotspot_,
                    static_cast<int>(pointer_drawn_y_) - pointer_hotspot_, size, size};
  quad(pointer_texture_, rect);
  pending_layout_.masks.push_back(rect);
}
void Presentation::draw_loading(uint64_t ticks) {
  if(ui_key_!="loading")upload_ui(render_loading_label(),"loading");
  const int x=(width_-ui_width_)/2,y=(height_-ui_height_)/2;
  pending_covered_ = true;
  glClearColor(0,0,0,1);glClear(GL_COLOR_BUFFER_BIT);
  quad(ui_,{x,y,ui_width_,ui_height_});
  // Shipping loader has two identical bars moving consecutively over 3s.
  const auto [start,end]=loading_bar(ui_width_,ticks-loading_started_-loading_cover_delay_ms);
  if(end>start){
    glEnable(GL_SCISSOR_TEST);glScissor(x+start,height_-y-ui_height_,end-start,4);
    glClearColor(160/255.f,160/255.f,160/255.f,1);glClear(GL_COLOR_BUFFER_BIT);glDisable(GL_SCISSOR_TEST);
  }
}
void Presentation::upload_ui(UIRaster raster, const std::string& key) {
  ui_key_=key; ui_width_=raster.width; ui_height_=raster.height;
  if(ui_width_ && ui_height_)upload_raster(ui_,raster);
}
void Presentation::ui(const std::string& text,const std::string&,bool full) {
  auto key=std::string(full?"message:":"notice:")+text+std::to_string(width_)+":"+std::to_string(height_);
  if(key!=ui_key_)upload_ui(render_message(text,width_,height_,full),key);
  const Bounds rect{0,full?0:height_-ui_height_,ui_width_,ui_height_};
  quad(ui_,rect);
  // A full message owns the screen; the bottom band leaves the work visible.
  if (full) pending_covered_ = true;
  else pending_layout_.masks.push_back(rect);
}
void Presentation::swap(const Surface* artwork) {
  const auto start = std::chrono::steady_clock::now();
  const bool changed =
      artwork && ((!kms_ && artwork->texture != last_frame_texture_) ||
                  artwork->frames != last_frame_number_ ||
                  drawing_occurrence_ != last_frame_occurrence_);
  if(budget_fd_>=0){
    // Only the preceding swap can renew demand. A pending or discarded
    // swap has no timestamp, even when latest() still reports an old frame.
    const auto last=feedback_->outcome(swaps_);
    timespec now{};
    const bool timed=last.clock==CLOCK_MONOTONIC && (last.flags & 1u) &&
                     clock_gettime(CLOCK_MONOTONIC,&now)==0;
    const auto ns=uint64_t(now.tv_sec)*1000000000ULL+now.tv_nsec;
    const bool fresh=timed && ns>=last.timestamp_ns && ns-last.timestamp_ns<=7ULL*last.refresh_ns;
    const bool eligible=changed && eligible_;
    const char demand=demand_.observe(last.timestamp_ns,last.refresh_ns,
                                      previous_eligible_ && eligible && fresh)?'1':'0';
    previous_eligible_=eligible;
    (void)send(budget_fd_,&demand,1,MSG_NOSIGNAL|MSG_DONTWAIT);
  }
  if (changed) ++frame_serial_;
  if (kms_) {
    kms_->submit(artwork ? frame_serial_ : 0, swaps_ + 1, plane_ui_);
    kms_->dispatch(*feedback_);
  } else {
    feedback_->before_swap(artwork ? frame_serial_ : 0, swaps_ + 1);
    // Surface/context loss must terminate the host so systemd/watchdog can
    // recover it; a responsive command loop with a dead UI is not healthy.
    (void)eglGetError();
    SDL_GL_SwapWindow(window_);
    require(eglGetError() == EGL_SUCCESS, "graphics_error",
            "Native display swap failed");
  }
  ++swaps_;
  const auto end = std::chrono::steady_clock::now();
  swap_timing_.add(std::chrono::duration<double,std::milli>(end-start).count());
  if (changed) {
    if (last_frame_ != std::chrono::steady_clock::time_point{})
      frame_timing_.add(std::chrono::duration<double,std::milli>(end-last_frame_).count());
    last_frame_ = end; last_frame_texture_ = artwork->texture; last_frame_number_ = artwork->frames; last_frame_occurrence_ = drawing_occurrence_;
  }
}
bool Presentation::can_present_direct(const Occurrence& occurrence,const Playback& playback) const {
  if(!playback.visible() || playback.visible()->id!=occurrence.id ||
     !playback.desired() || playback.desired()->id!=occurrence.id ||
     !playback.overlay().is_null() || playback.service_failure() || playback.composition_pending())return false;
  auto rect=bounds(occurrence.display);
  if(rect.width!=width_ || rect.height!=height_ ||
     display_color(occurrence.display.value("background","#000000"))!="#000000")return false;
  if(stage_ease_.unsettled(occurrence.id,rect,0))return false;
  auto now=SDL_GetTicks64();
  if(pointer_active_ && now-pointer_active_<5000)return false;
  if(playback.display_rejected() || !playback.presentation_failure().is_null() ||
     !playback.storage_error().empty() || playback.thermal_hold())return false;
  auto schedule=playback.state().value("scheduleOutcome",Json(nullptr));
  auto update=playback.state().value("updateOutcome",Json(nullptr));
  if((schedule.is_object() && schedule.value("outcome","")=="failed") ||
     (update.is_object() && update.value("contentBlocked",false)))return false;
  return !card_visible_;
}
std::optional<FrameSubmission> Presentation::draw(const Surface* artwork, const Occurrence* occurrence,
                        const Playback& playback, const Surface* backdrop,
                        float backdrop_opacity, const ArtworkBlend& blend) {
  const auto now = std::chrono::steady_clock::now();
  const auto ticks = SDL_GetTicks64();
  const bool pointer_visible = pointer_active_ && ticks-pointer_active_<5000;
  // A pointer that was hidden appears where the input is; it does not fly in
  // from where it was last drawn.
  if (!pointer_visible || !pointer_drawn_at_) { pointer_drawn_x_ = pointer_x_; pointer_drawn_y_ = pointer_y_; }
  else {
    const double elapsed = static_cast<double>(ticks - pointer_drawn_at_);
    pointer_drawn_x_ = pointer_ease(pointer_drawn_x_, pointer_x_, elapsed, pointer_ease_time_ms);
    pointer_drawn_y_ = pointer_ease(pointer_drawn_y_, pointer_y_, elapsed, pointer_ease_time_ms);
  }
  pointer_drawn_at_ = pointer_visible ? ticks : 0;
  const auto mode = playback.state()["settings"].value("tombstone","timed");
  drawing_occurrence_=occurrence ? occurrence->id : "";
  const auto& selected=playback.desired();
  if (!selected) {
    card_cast_.clear();
    card_clock_.select("",ticks);
  } else if (card_cast_!=selected->cast_id) {
    card_cast_=selected->cast_id;
    const auto& playlist=selected->playlist();
    std::string identity=playlist.contains("id") && playlist["id"].is_string() ? playlist["id"].get<std::string>() : "";
    if (identity.empty()) {
      Json works=Json::array();
      for (const auto& item:playlist.at("items"))
        works.push_back({item.value("id",Json(nullptr)),item.at("source")});
      identity=Json::array({selected->playlist_title,works}).dump();
    }
    card_clock_.select(identity,ticks);
  }
  const bool work_ready=selected && occurrence && occurrence->id==selected->id && artwork && blend.opacity>0;
  const auto& card_work=card_clock_.artwork(ticks,selected,playback.visible());
  const bool show_notice=!artwork && !playback.runtime_notice().is_null();
  auto schedule=playback.state().value("scheduleOutcome",Json(nullptr));
  auto update=playback.state().value("updateOutcome",Json(nullptr));
  bool overlay_panel=(schedule.is_object() && schedule.value("outcome","")=="failed") ||
                     (update.is_object() && update.value("contentBlocked",false)) ||
                     (playback.desired() && playback.desired()->stage=="failed") ||
                     !playback.recovery_error().empty() ||!playback.overlay().is_null() || playback.service_failure() || playback.thermal_hold() ||
                     !playback.presentation_failure().is_null() || !playback.storage_error().empty() ||
                     show_notice;
  const bool can_show=mode!="off" && !overlay_panel && !playback.display_rejected() && !playback.state()["sleeping"].get<bool>();
  const bool card_covering=card_clock_.visible(ticks,card_work && has_tombstone(*card_work),work_ready,can_show);
  // The card eases in and out. It owns the screen until its fade-out ends,
  // by which time its work may have changed or gone (card_work can be null).
  const float card_opacity=card_clock_.opacity(ticks);
  card_visible_=card_covering || card_opacity>0;
  // The cover also goes over the outgoing work while
  // the selected work has no frame to present. Failure cards, setup and
  // pairing panels, the rejection notice and sleep all take precedence.
  // A work still being fetched by its address can take minutes: the art on
  // screen stays uncovered until there is something to load.
  const bool loading=playback.desired() && !overlay_panel && !(artwork && playback.awaiting_local()) && !playback.display_rejected() &&
                     playback.state()["sleeping"]==false &&
                     (!artwork ||
                      (!work_ready && (awaiting_frame(*playback.desired()) ||
                                       // Once up, the cover stays until this work is drawn, not
                                       // merely until its first frame exists: the frames between
                                       // would show the previous work again.
                                       (loading_cover_ && loading_occurrence_==playback.desired()->id))));
  if(!loading)loading_occurrence_.clear();
  else if(loading_occurrence_!=playback.desired()->id){
    loading_occurrence_=playback.desired()->id;
    loading_started_=ticks;
  }
  const bool show_loading=loading && ticks-loading_started_>=loading_cover_delay_ms;
  loading_cover_=show_loading && !card_visible_;
  const auto* stage = blend.stage ? blend.stage : (occurrence ? &occurrence->display : nullptr);
  StagePlan uncached;
  auto& plan=passthrough_?plan_:uncached;
  if(stage) plan.update(*stage,width_,height_,passthrough_!=0);
  const auto eased=stage_ease_.step(stage&&occurrence?occurrence->id:"",width_,height_,
                                    stage?plan.target:Bounds{0,0,width_,height_},stage?plan.rgb:0,ticks);
  const int label_phase=show_loading?1+int((ticks-loading_started_-loading_cover_delay_ms)%3000/16):0;
  const bool pointer_pressed = pointer_visible && ticks < pointer_press_until_;
  // A progress/telemetry revision alone cannot change a settled native
  // page. Keep revisions for every visual effect, panel or transition.
  const bool held =
      kms_ && work_ready && selected->stage == "presented" &&
      artwork->display_revision == selected->display_revision &&
      artwork->opaque && !pointer_visible && !overlay_panel && !card_visible_ &&
      !show_loading && !playback.display_rejected() &&
      !playback.state()["sleeping"].get<bool>() && stage && !blend.outgoing &&
      !backdrop && blend.opacity == 1 && eased.phase >= 1 &&
      eased.bounds.x == 0 && eased.bounds.y == 0 &&
      eased.bounds.width == width_ && eased.bounds.height == height_;
  const DrawKey key{
      held ? 0 : playback.revision(),
      artwork ? (kms_ ? artwork->display_revision : artwork->texture) : 0,
      artwork ? artwork->frames : 0,
      occurrence ? occurrence->id : "",
      width_,
      height_,
      pointer_visible,
      card_covering ? card_work->id : "",
      pointer_pressed,
      pointer_visible ? pointer_drawn_x_ : 0,
      pointer_visible ? pointer_drawn_y_ : 0,
      label_phase,
      backdrop ? backdrop->texture : 0,
      backdrop ? backdrop->frames : 0,
      backdrop_opacity,
      blend.outgoing ? blend.outgoing->texture : 0,
      blend.outgoing ? blend.outgoing->frames : 0,
      blend.outgoing_opacity,
      blend.opacity,
      card_opacity,
      eased.phase};
  // Resubmitting an unchanged texture still consumes GPU/compositor work and
  // can block the next capture. UI revisions, geometry, pointer motion/expiry
  // and timed label expiry all independently invalidate composition.
  if ((kms_ && !kms_->available()) || draw_key_ == key ||
      (!kms_ && !draw_clock_.due(now)) ||
      (kms_ &&
       !kms_->due(artwork ? artwork->target_ns : 0, drawing_occurrence_)))
    return std::nullopt;
  eligible_=false;
  draw_key_ = key;
  activate();
  pending_layout_ = FrameLayout{};
  pending_layout_.width = width_;
  pending_layout_.height = height_;
  pending_layout_.occurrence = occurrence ? occurrence->id : "";
  pending_covered_ = false;
  opaque_card_ = card_opacity == 1;
  plane_ui_ = card_visible_ || (pointer_visible && playback.allows_input());
  if (card_covering) {
    auto key="card:"+card_work->id+":"+std::to_string(card_work->index)+card_work->document->digest+std::to_string(width_)+":"+std::to_string(height_);
    if (key != card_key_) {
      card_ = render_title_card(*card_work, width_, height_);
      card_key_ = key;
    }
  } else if (!card_visible_) {
    card_ = {};
    card_key_.clear();
  }
  const bool fullscreen =
      kms_ && stage && artwork && artwork->valid() &&
      !blend.outgoing && !backdrop && !overlay_panel &&
      !show_notice && !playback.display_rejected() &&
      !playback.state()["sleeping"].get<bool>() && eased.bounds.x == 0 &&
      eased.bounds.y == 0 && eased.bounds.width == width_ &&
      eased.bounds.height == height_;
  // A slow WebGL job can hold the graphics ring for seconds. Keep the
  // opaque artwork on its own plane and paint just the native UI without
  // queueing GL behind that job. Composite complex layer stacks as usual.
  if (fullscreen && !pointer_visible && !playback.offline_playback_degraded()) {
    std::optional<CoverPlane> cover;
    if (loading_cover_) {
      if (loader_.rgba.empty())
        loader_ = render_loading_label();
      cover = CoverPlane{CoverPlane::Loading, loader_.rgba, loader_.width, loader_.height, 1,
                         loading_bar(loader_.width, ticks-loading_started_-loading_cover_delay_ms)};
    } else if (card_visible_ && !card_.rgba.empty()) {
      cover = CoverPlane{CoverPlane::Title, card_.rgba, card_.width, card_.height, card_opacity};
      cover->title_key = card_key_;
      cover->art_opacity = blend.opacity;
      cover->red = eased.red;
      cover->green = eased.green;
      cover->blue = eased.blue;
    } else if (!card_visible_ && blend.opacity < 1) {
      cover = CoverPlane{CoverPlane::Fade, {}, 0, 0, 1-blend.opacity, {},
                         eased.red, eased.green, eased.blue};
    }
    if (cover && kms_->prepare_cover(*artwork, *cover)) {
      plane_ui_ = true;
      pending_covered_ = card_visible_ || loading_cover_;
      if (blend.opacity > 0)
        pending_layout_.artwork = eased.bounds;
      return FrameSubmission{blend.opacity > 0 ? artwork : nullptr};
    }
  }
  const bool scanout = fullscreen && blend.opacity == 1 && !show_loading &&
                       kms_->prepare(*artwork, plane_ui_);
  if (!scanout || plane_ui_) {
    glBindFramebuffer(GL_FRAMEBUFFER, 0);
    glViewport(0, 0, width_, height_);
    if (scanout)
      glClearColor(0, 0, 0, 0);
    else
      glClearColor(eased.red, eased.green, eased.blue, 1);
    glClear(GL_COLOR_BUFFER_BIT);
  }
  // Device setup can explicitly own the screen while playback sleeps. In its
  // absence sleep is black, including recent cursor and retained error UI.
  if(playback.state()["sleeping"]==true&&playback.overlay().is_null()){
    glClearColor(0,0,0,1);glClear(GL_COLOR_BUFFER_BIT);
    pending_layout_.occurrence.clear();
    return FrameSubmission{nullptr};
  }
  glEnable(GL_BLEND); glBlendFunc(GL_ONE, GL_ONE_MINUS_SRC_ALPHA);
  const bool outgoing_drawn = stage && blend.outgoing &&
                              blend.outgoing->valid() &&
                              blend.outgoing_opacity > 0;
  if (outgoing_drawn)
    artwork_quad(*blend.outgoing, eased.bounds, blend.outgoing_opacity);
  if (stage && artwork && artwork->valid() && blend.opacity > 0) {
    if (!scanout)
      artwork_quad(*artwork, eased.bounds, blend.opacity);
    pending_layout_.artwork = eased.bounds;
  }
  if (backdrop && backdrop->valid() && backdrop_opacity > 0) {
    artwork_quad(*backdrop, {0, 0, width_, height_}, backdrop_opacity);
    pending_covered_ = true;
  }
  auto overlay = playback.overlay();
  // Any overlay owns the screen for a capture, a narration-only one included.
  if (!overlay.is_null()) pending_covered_ = true;
  if (!overlay.is_null()) {
    // A narration-only setup state has no panel: paint nothing, dimmer included.
    if (!ff::overlay_panel(overlay).empty()) {
      auto key="panel:"+overlay.dump()+std::to_string(width_)+":"+std::to_string(height_);
      if(key!=ui_key_)upload_ui(render_panel(overlay,width_,height_),key);
      quad(ui_,{0,0,width_,height_});
    }
  } else if (playback.thermal_hold()) ui("Cooling down\nPlayback will resume when the device cools.","",true);
  else if(playback.service_failure()) ui("Service failed\nReconnecting device controls.","",true);
  else if (playback.memory_limited() && playback.desired() && playback.desired()->stage == "failed")
    ui("This artwork can't be displayed\n"+playback.desired()->error,"",true);
  else if (playback.offline_playback_degraded())
    ui("No internet connection\nSome artwork may be unavailable.", "", !artwork);
  else if (playback.display_rejected()) ui("Artwork could not be displayed\nThe requested artwork source could not be reached.","",false);
  else if (playback.desired() && playback.desired()->stage == "failed") ui("Artwork could not be displayed\n"+playback.desired()->error,"",true);
  else if (playback.desired() && playback.desired()->stage != "presented" && !playback.recovery_error().empty())
    ui("Retrying artwork\n"+playback.recovery_error(),"",!artwork);
  else if (!playback.presentation_failure().is_null())
    ui("Previous artwork stopped\n"+playback.presentation_failure().value("error",""),"",!artwork);
  else if (!playback.storage_error().empty()) ui("Playback state could not be saved\n"+playback.storage_error(),"",false);
  else if (auto outcome=playback.state().value("scheduleOutcome",Json(nullptr));outcome.is_object()&&outcome.value("outcome","")=="failed")
    ui("Scheduled playlist could not start\n"+outcome["error"].value("message","Unknown scheduling failure"),"",false);
  else if (auto outcome=playback.state().value("updateOutcome",Json(nullptr));outcome.is_object()&&outcome.value("contentBlocked",false)&&(!playback.desired()||outcome.value("outcome","")=="failed"))
    ui("Updated playlist is blocked\nChange content preferences or choose another playlist","",!artwork);
  else if (show_loading && !card_visible_) draw_loading(ticks);
  else if(show_notice) ui("Offline artwork is incomplete\n"+playback.runtime_notice().value("message","Unavailable live dependencies"),"",!artwork);
  else if (card_visible_) {
    // A fade can switch back to GL after a plane test or pointer change.
    if (!card_.rgba.empty()) {
      if (card_key_ != ui_key_) {
        upload_raster(ui_, card_);
        ui_key_ = card_key_;
      }
      quad(ui_, {0,0,width_,height_}, card_opacity);
      pending_covered_ = true;
    }
  }
  if (pointer_visible && playback.allows_input() && !card_visible_) draw_pointer(pointer_pressed);
  // Clean: the work the device means to show, presented, drawn alone at full
  // opacity with its stage at rest. A crossfade, an easing margin or any
  // screen-owning UI makes the frame no evidence of how the work renders.
  const auto& desired = playback.desired();
  pending_layout_.clean = pending_layout_.artwork && !pending_covered_ && !outgoing_drawn &&
                          blend.opacity >= 1 && eased.phase >= 1 && occurrence && desired &&
                          desired->id == occurrence->id && desired->stage == "presented";
  eligible_=budget_fd_>=0 && pending_layout_.clean && pending_layout_.masks.empty() &&
            !overlay_panel && !card_visible_ && !show_loading && !pointer_visible &&
            !backdrop && !blend.outgoing && blend.opacity==1 &&
            drawing_occurrence_==last_frame_occurrence_;
  if (scanout && plane_ui_ && !kms_->finish_overlay()) {
    draw_key_.reset();
    return std::nullopt;
  }
  return FrameSubmission{blend.opacity > 0 ? artwork : nullptr};
}
void Presentation::submit(const FrameSubmission& frame) {
  swap(frame.artwork);
  if (!kms_)
    layout_record_.publish(pending_layout_, LayoutRecord::Clock::now());
}
void Presentation::dispatch_output() {
  if (!kms_)
    return;
  const bool pending = !kms_->available();
  kms_->dispatch(*feedback_);
  if (pending && kms_->available())
    layout_record_.publish(pending_layout_, LayoutRecord::Clock::now());
  kms_->capture([](const DmaFrame& art, const DmaFrame* ui, uint16_t alpha, unsigned char* pixels) {
    // Imported DMA-BUF row zero is the top logical row. Read only the
    // completed front while both leases are held, never a queued page.
    auto read_plane = [](const DmaFrame& dma, unsigned char* target) {
      require(dma.count == 1 && !dma.visible.width &&
              (dma.format == DRM_FORMAT_ARGB8888 || dma.format == DRM_FORMAT_XRGB8888 ||
               dma.format == DRM_FORMAT_ABGR8888 || dma.format == DRM_FORMAT_XBGR8888),
              "graphics_error", "Unsupported capture format");
      const GLuint imported = import_dma_texture(dma);
      GLuint fbo = 0;
      glGenFramebuffers(1, &fbo);
      glBindFramebuffer(GL_READ_FRAMEBUFFER, fbo);
      glFramebufferTexture2D(GL_READ_FRAMEBUFFER, GL_COLOR_ATTACHMENT0, GL_TEXTURE_2D, imported, 0);
      const bool complete = glCheckFramebufferStatus(GL_READ_FRAMEBUFFER) == GL_FRAMEBUFFER_COMPLETE;
      if (complete)
        glReadPixels(0, 0, dma.width, dma.height, GL_RGBA, GL_UNSIGNED_BYTE, target);
      glBindFramebuffer(GL_READ_FRAMEBUFFER, 0);
      glDeleteFramebuffers(1, &fbo);
      glDeleteTextures(1, &imported);
      require(complete && glGetError() == GL_NO_ERROR, "graphics_error", "KMS readback failed");
    };
    read_plane(art, pixels);
    const size_t bytes = size_t(art.width) * art.height * 4;
    std::vector<unsigned char> overlay;
    if (ui) {
      overlay.resize(bytes);
      read_plane(*ui, overlay.data());
    }
    for (size_t i = 0; i < bytes; i += 4) {
      if (ui)
        for (size_t c = i; c < i + 3; ++c)
          pixels[c] = cover_channel(pixels[c], overlay[c], overlay[i + 3], alpha);
      pixels[i + 3] = 255;
    }
  });
}
bool Presentation::events(const std::function<void(const Json&)>& input) {
  activate();
  auto reset=reinterpret_cast<PFNGLGETGRAPHICSRESETSTATUSKHRPROC>(eglGetProcAddress("glGetGraphicsResetStatusKHR"));
  require(!reset || reset()==GL_NO_ERROR,"graphics_error","Native graphics context reset");
  require(glGetError()!=GL_CONTEXT_LOST_KHR,"graphics_error","Native graphics context lost");
  if (kms_) {
    kms_->input(input);
    return true;
  }
  SDL_Event event;
  while(SDL_PollEvent(&event)) {
    if(event.type==SDL_QUIT)return false;
    // Re-map/exposure can require resubmission even when the artwork and
    // dimensions are unchanged (for example after display reconnection).
    if(event.type==SDL_WINDOWEVENT && (event.window.event==SDL_WINDOWEVENT_EXPOSED ||
       event.window.event==SDL_WINDOWEVENT_SHOWN || event.window.event==SDL_WINDOWEVENT_RESTORED ||
       event.window.event==SDL_WINDOWEVENT_SIZE_CHANGED || event.window.event==SDL_WINDOWEVENT_DISPLAY_CHANGED))
      draw_key_.reset();
    if(event.type==SDL_WINDOWEVENT && event.window.event==SDL_WINDOWEVENT_SIZE_CHANGED)SDL_GL_GetDrawableSize(window_,&width_,&height_);
    if(event.type==SDL_WINDOWEVENT && event.window.event==SDL_WINDOWEVENT_FOCUS_LOST)input({{"kind","releaseAll"}});
    // Pointer focus coming back to the host (a direct worker's surface
    // unmapping) arrives as motion with no movement. Taking it for a move
    // would show the cursor and hold direct output for 5 s on every switch.
    if(event.type==SDL_MOUSEMOTION && (event.motion.xrel || event.motion.yrel)){
      int logical_width=1,logical_height=1;SDL_GetWindowSize(window_,&logical_width,&logical_height);
      input({{"kind","move"},{"x",double(event.motion.x)*width_/std::max(1,logical_width)},{"y",double(event.motion.y)*height_/std::max(1,logical_height)}});
    }
    if(event.type==SDL_MOUSEBUTTONDOWN||event.type==SDL_MOUSEBUTTONUP)input({{"kind","button"},{"button",event.button.button},{"down",event.type==SDL_MOUSEBUTTONDOWN},{"clicks",event.button.clicks}});
    if(event.type==SDL_MOUSEWHEEL)input({{"kind","wheel"},{"dx",event.wheel.x*40},{"dy",event.wheel.y*40}});
    if(event.type==SDL_TEXTINPUT)input({{"kind","text"},{"text",event.text.text}});
    if(event.type==SDL_KEYDOWN||event.type==SDL_KEYUP)input({{"kind","key"},{"usage",int(event.key.keysym.scancode)},{"down",event.type==SDL_KEYDOWN}});
  }
  feedback_->poll();
  return true;
}
void Presentation::browser_feedback(double elapsed_ms, bool fallback) {
  if (fallback) ++browser_feedback_fallbacks_;
  else browser_feedback_timing_.add(elapsed_ms);
}
Json Presentation::metrics() const {
  return {{"unitOpacityDraws",fast_},{"stagePlanHits",plan_.hits},
          {"gpuCopies", gpu_copies_},
          {"cpuCopies", cpu_copies_},
          {"coalescedFrames", coalesced_frames_},
          {"directTextureImports", direct_imports_},
          {"copyMilliseconds", copy_ms_},
          {"swaps", swaps_},
          {"copyTiming", copy_timing_.json()},
          {"copyFenceLatency", copy_fence_timing_.json()},
          {"swapTiming", swap_timing_.json()},
          {"newFrameSubmissionTiming", frame_timing_.json()},
          {"browserFeedbackDelay", browser_feedback_timing_.json()},
          {"browserFeedbackFallbacks", browser_feedback_fallbacks_},
          {"waylandPresentation", feedback_->metrics()}};
}
}
