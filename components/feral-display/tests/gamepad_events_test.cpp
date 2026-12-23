#include "ff/gamepad_events.hpp"
#include <iostream>
#include <string>

// udev's messages as they arrive on an FF1: "libudev", a binary header that
// itself holds NUL bytes, then the properties.
static std::string message(std::initializer_list<const char*> properties) {
  std::string out("libudev\0\xfe\xed\xca\xfe\x28\0\0\0\x28\0\0\0", 20);
  out.resize(40);
  for (const char* property : properties) out.append(property).push_back('\0');
  return out;
}
int main() {
  int failures = 0;
  const auto check = [&](bool ok, const char* what) { if (!ok) { std::cerr << "FAIL: " << what << '\n'; ++failures; } };
  check(ff::gamepad_event(message({"ACTION=add", "SUBSYSTEM=input", "DEVNAME=/dev/input/js0", "ID_INPUT_JOYSTICK=1"})), "a pad arrives");
  check(ff::gamepad_event(message({"ACTION=remove", "SUBSYSTEM=input", "ID_INPUT_JOYSTICK=1"})), "a pad leaves");
  check(!ff::gamepad_event(message({"ACTION=add", "SUBSYSTEM=input", "ID_INPUT_KEYBOARD=1"})), "keyboards stay outside");
  check(!ff::gamepad_event(message({"ACTION=add", "SUBSYSTEM=input", "ID_INPUT_JOYSTICK=0"})), "explicitly not a pad");
  check(!ff::gamepad_event(message({"ACTION=add", "SUBSYSTEM=usb", "ID_INPUT_JOYSTICK=1"})), "other subsystems stay outside");
  check(!ff::gamepad_event(std::string("add@/devices/x\0SUBSYSTEM=input\0ID_INPUT_JOYSTICK=1\0", 52)), "the kernel's own form is not udev's");
  check(!ff::gamepad_event(""), "empty");
  return failures != 0;
}
