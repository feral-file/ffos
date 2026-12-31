#include "ff/cef_health_probe.hpp"
#include <stdexcept>

using namespace std::chrono;
using Probe = ff::CefHealthProbe;
using Action = Probe::Action;

void expect(Action actual, Action expected) {
  if (actual != expected) throw std::runtime_error("Unexpected layout health probe decision");
}

int main() {
  const Probe::Clock::time_point start{};
  Probe slow(start);
  expect(slow.poll(start + 5s, true), Action::send);
  expect(slow.poll(start + 13s, true), Action::none);  // swap before write
  slow.written(start + 13s);
  expect(slow.poll(start + 21186ms, true), Action::none);  // observed 8.186s swap
  expect(slow.poll(start + 21210ms, true), Action::none);
  slow.answered();
  expect(slow.poll(start + 21220ms, true), Action::send);

  Probe hung(start);
  expect(hung.poll(start + 5s, true), Action::send);
  hung.written(start + 5s);
  // A missed polling window cannot exempt a renderer from subsequent checks.
  expect(hung.poll(start + 15s, true), Action::none);
  for (int i = 1; i < 49; ++i)
    expect(hung.poll(start + 15s + i * 100ms, true), Action::none);
  expect(hung.poll(start + 19900ms, true), Action::reply_timeout);

  Probe blocked(start);
  expect(blocked.poll(start + 5s, true), Action::send);
  for (int i = 1; i < 50; ++i)
    expect(blocked.poll(start + 5s + i * 100ms, true, true), Action::none);
  expect(blocked.poll(start + 10s, true, true), Action::write_timeout);

  Probe graphics(start);
  expect(graphics.poll(start + 5s, true), Action::send);
  graphics.written(start + 5s);
  if (graphics.needs_pressure_check()) throw std::runtime_error("Probed before grace interval");
  for (int i = 1; i <= 83; ++i)
    expect(graphics.poll(start + 5s + i * 100ms, true, true), Action::none);
  graphics.answered();
  Probe saturated(start);
  expect(saturated.poll(start + 5s, true), Action::send);
  saturated.written(start + 5s);
  for (int i = 1; i < 150; ++i) {
    bool sample = saturated.needs_pressure_check();
    if (sample != (i > 10 && i <= 110)) throw std::runtime_error("Unbounded pressure sampling");
    expect(saturated.poll(start + 5s + i * 100ms, true, sample), Action::none);
  }
  expect(saturated.poll(start + 20s, true, true), Action::reply_timeout);
  expect(graphics.poll(start + 13400ms, true), Action::send);
  graphics.written(start + 13400ms);
  for (int i = 1; i < 150; ++i)
    expect(graphics.poll(start + 13400ms + i * 100ms, true, true), Action::none);
  expect(graphics.poll(start + 28400ms, true, true), Action::reply_timeout);

  // An intermittent wait must not clear silence already observed.
  Probe intermittent(start);
  expect(intermittent.poll(start + 5s, true), Action::send);
  intermittent.written(start + 5s);
  for (int i = 1; i < 100; ++i)
    expect(intermittent.poll(start + 5s + i * 100ms, true, i % 2 != 0),
           Action::none);
  expect(intermittent.poll(start + 15s, true), Action::reply_timeout);
}
