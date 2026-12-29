#pragma once
#include "ff/input.hpp"
#include "ff/scanout.hpp"
#include <cerrno>
#include <libinput.h>
#include <libudev.h>
#include <linux/input-event-codes.h>
#include <map>
#include <unistd.h>
#include <xkbcommon/xkbcommon.h>

namespace ff {
// Input and KMS share one seat. Disconnects must release pressed keys and
// buttons even if the occurrence still owns the same private wl_seat.
class SeatInput {
  libseat *seat;
  std::map<int, int> devices;
  libinput *context = nullptr;
  xkb_context *xkb = xkb_context_new(XKB_CONTEXT_NO_FLAGS);
  xkb_state *keys = nullptr;
  std::map<int, int> usages;
  int rotation;
  int panel_w, panel_h;
  static int open_device(const char *path, int, void *data) {
    auto &self = *static_cast<SeatInput *>(data);
    int fd = -1;
    int id = libseat_open_device(self.seat, path, &fd);
    if (id < 0)
      return -errno;
    self.devices[fd] = id;
    return fd;
  }
  static void close_device(int fd, void *data) {
    auto &self = *static_cast<SeatInput *>(data);
    auto it = self.devices.find(fd);
    if (it != self.devices.end()) {
      libseat_close_device(self.seat, it->second);
      self.devices.erase(it);
    }
    close(fd);
  }

public:
  int fd() const { return context ? libinput_get_fd(context) : -1; }
  SeatInput(libseat *owner, int degrees, int w, int h)
      : seat(owner), rotation(degrees), panel_w(w), panel_h(h) {
    static constexpr libinput_interface api = {open_device, close_device};
    auto u = udev_new();
    if (!u)
      return;
    context = libinput_udev_create_context(&api, this, u);
    udev_unref(u);
    if (!context)
      return;
    if (libinput_udev_assign_seat(context, libseat_seat_name(seat)) < 0) {
      libinput_unref(context);
      context = nullptr;
      return;
    }
    for (int usage = 4; usage < 232; usage++) {
      try {
        usages.emplace(physical_key(usage).native_key, usage);
      } catch (const Error &) {
      }
    }
    if (auto map = xkb ? xkb_keymap_new_from_names(xkb, nullptr,
                                                   XKB_KEYMAP_COMPILE_NO_FLAGS)
                       : nullptr) {
      keys = xkb_state_new(map);
      xkb_keymap_unref(map);
    }
  }
  ~SeatInput() {
    if (context)
      libinput_unref(context);
    if (keys)
      xkb_state_unref(keys);
    if (xkb)
      xkb_context_unref(xkb);
  }
  void poll(const std::function<void(const Json &)> &emit) {
    if (!context)
      return;
    libinput_dispatch(context);
    while (auto event = libinput_get_event(context)) {
      auto type = libinput_event_get_type(event);
      if (type == LIBINPUT_EVENT_DEVICE_REMOVED) {
        emit({{"kind", "releaseAll"}});
        if (keys)
          xkb_state_update_mask(keys, 0, 0, 0, 0, 0, 0);
      } else if (type == LIBINPUT_EVENT_KEYBOARD_KEY) {
        auto key = libinput_event_get_keyboard_event(event);
        const int code = libinput_event_keyboard_get_key(key) + 8;
        bool down = libinput_event_keyboard_get_key_state(key) ==
                    LIBINPUT_KEY_STATE_PRESSED;
        if (down && code == KEY_F2 + 8 && keys &&
            xkb_state_mod_name_is_active(keys, XKB_MOD_NAME_CTRL, XKB_STATE_MODS_EFFECTIVE) > 0 &&
            xkb_state_mod_name_is_active(keys, XKB_MOD_NAME_ALT, XKB_STATE_MODS_EFFECTIVE) > 0) {
          libseat_switch_session(seat, 2);
          libinput_event_destroy(event);
          continue;
        }
        if (usages.contains(code))
          emit({{"kind", "key"}, {"usage", usages.at(code)}, {"down", down}});
        if (keys) {
          xkb_state_update_key(keys, code, down ? XKB_KEY_DOWN : XKB_KEY_UP);
          char text[64]{};
          int n = xkb_state_key_get_utf8(keys, code, text, sizeof text);
          if (down && n > 0 && n < 64 &&
              static_cast<unsigned char>(text[0]) >= 32 && text[0] != 127)
            emit({{"kind", "text"}, {"text", text}});
        }
      } else if (type == LIBINPUT_EVENT_POINTER_MOTION) {
        auto p = libinput_event_get_pointer_event(event);
        emit({{"kind", "move"},
              {"dx", libinput_event_pointer_get_dx(p)},
              {"dy", libinput_event_pointer_get_dy(p)}});
      } else if (type == LIBINPUT_EVENT_POINTER_MOTION_ABSOLUTE) {
        auto p = libinput_event_get_pointer_event(event);
        auto x = libinput_event_pointer_get_absolute_x_transformed(p, panel_w);
        auto y = libinput_event_pointer_get_absolute_y_transformed(p, panel_h);
        auto [u, v] = panel_point(x, y, panel_w, panel_h, rotation);
        emit({{"kind", "move"}, {"x", u}, {"y", v}});
      } else if (type == LIBINPUT_EVENT_POINTER_BUTTON) {
        auto p = libinput_event_get_pointer_event(event);
        auto code = libinput_event_pointer_get_button(p);
        if (code == BTN_LEFT || code == BTN_RIGHT || code == BTN_MIDDLE)
          emit({{"kind", "button"},
                {"button", code == BTN_LEFT    ? 1
                           : code == BTN_RIGHT ? 3
                                               : 2},
                {"down", libinput_event_pointer_get_button_state(p) ==
                             LIBINPUT_BUTTON_STATE_PRESSED},
                {"clicks", 1}});
      } else if (type == LIBINPUT_EVENT_POINTER_SCROLL_WHEEL ||
                 type == LIBINPUT_EVENT_POINTER_SCROLL_FINGER ||
                 type == LIBINPUT_EVENT_POINTER_SCROLL_CONTINUOUS) {
        auto p = libinput_event_get_pointer_event(event);
        auto axis = [p, type](libinput_pointer_axis direction) {
          if (!libinput_event_pointer_has_axis(p, direction))
            return 0.0;
          if (type == LIBINPUT_EVENT_POINTER_SCROLL_WHEEL)
            return wheel_delta(
                libinput_event_pointer_get_scroll_value_v120(p, direction));
          return finger_delta(
              libinput_event_pointer_get_scroll_value(p, direction));
        };
        emit({{"kind", "wheel"},
              {"dx", axis(LIBINPUT_POINTER_AXIS_SCROLL_HORIZONTAL)},
              {"dy", axis(LIBINPUT_POINTER_AXIS_SCROLL_VERTICAL)}});
      }
      libinput_event_destroy(event);
    }
  }
};
} // namespace ff
