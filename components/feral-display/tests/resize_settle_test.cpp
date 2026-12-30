#include "ff/resize_settle.hpp"
#include <stdexcept>
using namespace std::chrono_literals;
static void check(bool value, const char* message) {
  if (!value) throw std::runtime_error(message);
}
int main() {
  const ff::ResizeSettle::Clock::time_point start{};
  ff::ResizeSettle size(3840, 2160);
  check(!size.update(3840, 2160, start) && !size.settled(start + 1h), "A work at its opening size is left alone");

  // Rotation: the host asks again on every pass with the same new size.
  check(size.update(2160, 3840, start), "A rotation is a size change");
  for (auto at = 4ms; at < 500ms; at += 4ms) {
    check(!size.update(2160, 3840, start + at), "The same size is one change");
    check(!size.settled(start + at), "Reopened before the size settled");
  }
  check(size.settled(start + 500ms), "A rotated work is reopened");

  // A drag restarts the wait. Ending on the opening size still needs a reopen.
  ff::ResizeSettle drag(3840, 2160);
  check(drag.update(3072, 1728, start) && drag.update(3456, 1944, start + 400ms) &&
        drag.update(3840, 2160, start + 800ms), "Each step is a change");
  check(!drag.settled(start + 1200ms), "Reopened during a drag");
  check(drag.settled(start + 1300ms), "A work returned to its opening size is reopened");
}
