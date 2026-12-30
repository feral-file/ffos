#pragma once
#include <string_view>

namespace ff {
// Whether a udev message (libudev's wire form: a binary header, then
// NUL-terminated KEY=value properties) announces a gamepad.
inline bool gamepad_event(std::string_view message) {
  using namespace std::string_view_literals;
  return message.starts_with("libudev\0"sv) && message.find("\0SUBSYSTEM=input\0"sv) != message.npos &&
         message.find("\0ID_INPUT_JOYSTICK=1\0"sv) != message.npos;
}

// Chromium follows gamepads that come and go by itself, from udev's netlink
// events. An artwork worker has its own network namespace, where udev never
// sends any, so the launcher leaves a relay outside that repeats the gamepad
// events into it. The work keeps running: no pad ever restarts a worker.
//
// The relay needs a socket that belongs to the worker's namespace. The worker
// opens one before Chromium starts and hands it out over a private channel.
// Only the relay can send on it: the kernel asks for CAP_NET_ADMIN over the
// namespace, which its owner has from outside and nothing inside has.

// Launcher: starts the relay, which dies with the calling process (and with
// what that process execs). Returns the worker's end of the channel, to be
// inherited, or -1; the work then still reads pads connected before it started.
int start_gamepad_relay();
// Worker: hands the socket out and closes the channel.
void join_gamepad_relay(int channel);
}
