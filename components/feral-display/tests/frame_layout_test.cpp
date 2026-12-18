#include "ff/frame_layout.hpp"
#include <stdexcept>
using namespace std::chrono;
int main() {
  const auto check = [](bool ok, const char* what) { if (!ok) throw std::runtime_error(what); };
  ff::LayoutRecord record;
  const ff::LayoutRecord::Clock::time_point start{};
  auto empty = record.read(start);
  check(empty["revision"] == 0 && empty["clean"] == false && empty["artwork"].is_null(), "No frame is never clean");
  ff::FrameLayout frame;
  frame.width = 1920; frame.height = 1080; frame.occurrence = "a";
  frame.artwork = ff::Bounds{96, 54, 1728, 972};
  frame.clean = true;
  record.publish(frame, start);
  auto first = record.read(start + milliseconds(250));
  check(first["revision"] == 1 && first["ageMs"] == 250 && first["clean"] == true, "First frame publishes");
  check(first["artwork"] == ff::Json({{"x",96},{"y",54},{"width",1728},{"height",972}}), "Artwork rectangle in output pixels");
  // Every animated frame republishes an identical layout: the revision and age hold.
  record.publish(frame, start + milliseconds(100));
  auto same = record.read(start + milliseconds(300));
  check(same["revision"] == 1 && same["ageMs"] == 300, "An unchanged layout keeps its revision and age");
  // The pointer appears: a mask, a new revision, the age restarts.
  frame.masks.push_back({10, 20, 32, 32});
  record.publish(frame, start + milliseconds(400));
  auto pointer = record.read(start + milliseconds(410));
  check(pointer["revision"] == 2 && pointer["ageMs"] == 10 && pointer["masks"].size() == 1 && pointer["masks"][0]["x"] == 10, "A mask change is a new layout");
  // And disappears again: A -> B -> A still advances, so two reads around a capture see it.
  frame.masks.clear();
  record.publish(frame, start + milliseconds(500));
  check(record.read(start + milliseconds(500))["revision"] == 3, "Returning to an earlier layout is still a change");
  frame.clean = false;
  record.publish(frame, start + milliseconds(600));
  check(record.read(start + milliseconds(600))["clean"] == false, "Covered frame reports not clean");
}
