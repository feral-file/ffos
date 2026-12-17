#include "ff/playback.hpp"
#include <algorithm>
#include <filesystem>
#include <iostream>

namespace {
void check(bool value, const std::string& reason) { if (!value) throw std::runtime_error(reason); }
std::string url(const std::string& name) { return "https://example.org/" + name; }
ff::Json items(const std::vector<std::string>& names) {
  auto list = ff::Json::array();
  for (const auto& name : names) list.push_back({{"id", name}, {"source", url(name)}, {"duration", 1}, {"contentRating", name.starts_with("mature") ? "mature" : "general"}});
  return list;
}
// One player over its own store. `now` moves only through later().
struct Wall {
  std::string path;
  std::unique_ptr<ff::Store> store;
  std::unique_ptr<ff::Playback> p;
  int64_t now = 1000;
  explicit Wall(const std::filesystem::path& directory) : path((directory / (ff::uuid() + ".sqlite")).string()) { start(); }
  void start() { p.reset(); store.reset(); store = std::make_unique<ff::Store>(path); p = std::make_unique<ff::Playback>(*store); p->tick(now, now); }
  void broken(const std::vector<std::string>& names) {
    auto sources = ff::Json::array();
    for (const auto& name : names) sources.push_back(url(name));
    p->command("brokenSources.set", {{"sources", sources}});
  }
  void cast(const std::vector<std::string>& names, int index = 0) {
    p->command("playback.replace", {{"playlist", {{"items", items(names)}}}, {"index", index}});
  }
  std::string selected() const { return p->desired() ? p->desired()->item["id"].get<std::string>() : ""; }
  std::string show() { auto id = p->desired()->id; p->committed(id); p->presented(id); return id; }
  void later(int64_t ms = 1100) { now += ms; p->tick(now, now); }
  // Fails the selected work until its recovery budget is gone.
  void exhaust() {
    const auto work = p->desired()->index;
    for (int i = 0; i < 4 && p->desired()->index == work; ++i) { p->failed(p->desired()->id, "dead"); later(5000); }
  }
  ff::Json skipped() const { return p->snapshot()["skippedIndices"]; }
};
using Names = std::vector<std::string>;
}

int main() {
  auto directory = std::filesystem::temp_directory_path() / ("ff-broken-" + ff::uuid());
  std::filesystem::create_directory(directory);
  try {
    {
      Wall w(directory);
      check(w.skipped() == ff::Json::array(), "skippedIndices is always present");
      w.broken({"b", "c"});
      w.cast({"a", "b", "c", "d"}, 1);
      check(w.selected() == "d" && w.p->state()["index"] == 3, "A cast onto a broken work lands on the next good one");
      check(w.skipped() == ff::Json({1, 2}), "Broken works are reported skipped");
      check(w.p->snapshot()["playlist"]["items"].size() == 4, "Broken works stay in the list");
      w.show(); w.later();
      check(w.selected() == "a", "Repeat wraps to the next good work");
      w.show(); w.later();
      check(w.selected() == "d", "An advance passes over every broken work");
      const auto shown = w.show();
      w.p->command("playback.select", {{"index", 1}});
      check(w.p->desired()->id == shown, "A move that lands back on the work showing keeps its renderer");
      w.p->command("playback.select", {{"index", 0}});
      w.show();
      w.p->command("playback.select", {{"index", 2}});
      check(w.selected() == "d", "An explicit move passes over a broken work");
      // Healing: the next set lacks the source.
      w.broken({"c"});
      w.p->command("playback.select", {{"index", 1}});
      check(w.selected() == "b" && w.skipped() == ff::Json({2}), "A healed work plays again");
    }
    {
      Wall w(directory);
      w.cast({"a", "b", "c"});
      const auto shown = w.show();
      const auto revision = w.p->revision();
      w.broken({"a", "b"});
      check(w.p->desired()->id == shown && w.p->visible()->id == shown, "A work that turns broken on screen keeps playing");
      check(w.p->revision() == revision + 1, "A new set is published");
      check(w.skipped() == ff::Json({1}), "The work on screen is never reported skipped");
      w.broken({"b", "a"});
      check(w.p->revision() == revision + 1, "The same set changes nothing");
      w.cast({"a", "b", "c"});
      check(w.p->desired()->id == shown, "Casting the list again keeps the work showing");
      w.p->command("playback.refresh", ff::Json::object());
      check(w.selected() == "a", "A reload retries the work it was asked for");
      w.show(); w.later();
      check(w.selected() == "c", "The next slot passes over the broken work");
      const auto good = w.show();
      w.cast({"a", "b", "c"});
      check(w.p->desired()->id == good && w.p->state()["index"] == 2, "A cast that lands on the work showing keeps its renderer");
    }
    {
      Wall w(directory);
      w.broken({"a", "b"});
      w.cast({"a", "b"}, 1);
      check(w.selected() == "b" && w.skipped().empty(), "With every work broken the requested one plays");
      w.show(); w.later();
      check(w.selected() == "a", "An all-broken list still advances");
      // A blocked work is not a playable alternative.
      w.p->command("policy.set", {{"version", 1}, {"showMatureContent", false}, {"strictPersonal", false}, {"blockUnratedCurated", true}});
      w.cast({"mature", "a", "b"}, 2);
      check(w.selected() == "b" && w.skipped().empty(), "A blocked work does not count as playable");
      w.cast({"a", "mature", "c"});
      check(w.selected() == "c", "Passing over a broken work never lands on a blocked one");
    }
    {
      Wall w(directory);
      w.p->command("playback.mode", {{"loop", "one"}});
      w.broken({"a"});
      w.cast({"a", "b"});
      const auto only = w.show();
      check(w.selected() == "a" && w.skipped().empty(), "Repeat one plays the requested work");
      w.later();
      check(w.p->desired()->id == only, "Repeat one repeats a broken work");
    }
    {
      Wall w(directory);
      w.p->command("playback.mode", {{"loop", "none"}});
      w.broken({"b", "d"});
      w.cast({"a", "b", "c", "d"});
      w.show(); w.later();
      check(w.selected() == "c", "Repeat off passes over a broken work");
      const auto last = w.show(); w.later(); w.later();
      check(w.p->desired()->id == last, "Repeat off holds the last good work");
      check(w.skipped() == ff::Json({1, 3}), "The broken tail is reported skipped");
      w.p->command("playback.select", {{"index", 3}});
      check(w.selected() == "d", "Repeat off does not wrap past the end");
    }
    {
      // Shuffle: the walk follows the play order, not the document order.
      Wall w(directory);
      w.cast({"a", "b", "c", "d", "e", "f"});
      w.show();
      w.p->command("playback.mode", {{"shuffle", true}});
      const auto order = w.p->state()["order"].get<std::vector<int>>();
      const Names names = {"a", "b", "c", "d", "e", "f"};
      w.broken({names[order[1]], names[order[2]]});
      w.later();
      check(w.p->desired()->index == order[3], "A shuffled advance follows the play order");
      w.show();
      w.p->command("playback.select", {{"index", order[1]}});
      check(w.p->desired()->index == order[3], "A shuffled move follows the play order");
      auto expected = std::vector<int>{order[1], order[2]};
      std::sort(expected.begin(), expected.end());
      check(w.skipped() == ff::Json(expected), "Skipped indices are document indices in ascending order");
    }
    {
      // Refreshes: one that keeps the work showing, and one queued until its
      // slot ends.
      Wall w(directory);
      w.broken({"b", "x"});
      w.cast({"a", "b"});
      const auto shown = w.show();
      w.p->command("playback.update", {{"items", items({"b", "a", "x", "c"})}});
      check(w.p->desired()->id == shown && w.skipped() == ff::Json({0, 2}), "A refresh keeps the work showing");
      w.later();
      check(w.selected() == "c", "The refreshed list passes over broken works");
      w.show();
      w.p->command("playback.update", {{"items", items({"x", "y"})}});
      check(w.selected() == "c", "A refresh without the work showing waits for its slot");
      w.later();
      check(w.selected() == "y", "A queued refresh lands past its broken first work");
      w.show();
      w.broken({"x", "z"});
      w.p->command("playback.update", {{"items", items({"z", "a"})}, {"retireBlockedCurrent", true}});
      check(w.selected() == "a", "A refresh that retires the work lands past a broken one");
    }
    {
      // A scheduled cast and a displayAt plan, each with a broken first work.
      Wall w(directory);
      w.broken({"x", "t"});
      w.cast({"a"});
      w.show();
      w.p->command("schedule.set", {{"playlist", {{"items", items({"x", "y"})}}}, {"atMs", w.now + 500}});
      w.later(600);
      check(w.selected() == "y", "A scheduled cast lands past a broken work");
      w.show();
      w.p->command("playback.replace", {{"playlist", {{"items", items({"a", "t", "u"})}}},
                                        {"activationTimes", {1, w.now + 5000, w.now + 5000}}});
      check(w.selected() == "a", "The due cohort plays");
      w.show(); w.later(5100);
      check(w.selected() == "u", "A displayAt boundary lands past a broken work");
    }
    {
      // While a refresh waits for its activation the held frame stays put.
      Wall w(directory);
      w.cast({"a", "b"});
      w.show();
      w.p->command("playback.update", {{"items", items({"b"})}, {"activationTimes", {w.now + 60000}}});
      w.broken({"a"});
      w.p->command("playback.sleep", {{"sleeping", true}});
      w.p->command("playback.sleep", {{"sleeping", false}});
      check(w.selected() == "a", "A held slot does not move into a list that is not due");
    }
    {
      // Failures: good works first, then a broken one over an empty wall.
      Wall w(directory);
      w.broken({"b"});
      w.cast({"a", "b", "c"});
      w.exhaust();
      check(w.selected() == "c", "A failed work gives way to a good one");
      w.exhaust();
      check(w.selected() == "b", "A broken work is tried before the wall stays empty");
      w.exhaust();
      check(w.selected() == "b" && !w.p->visible(), "Every work had its turn once");
    }
    {
      Wall w(directory);
      w.broken({"b"});
      w.cast({"a", "b", "c"});
      w.start();
      check(w.skipped().empty(), "A restarted player holds no broken sources");
      w.show(); w.later();
      check(w.selected() == "b", "A restarted player skips nothing until it is told again");
    }
    {
      Wall w(directory);
      w.broken({"b"});
      w.cast({"a", "b", "c"});
      for (const auto& bad : {ff::Json::object(), ff::Json{{"sources", "x"}}, ff::Json{{"sources", {1}}}, ff::Json{{"sources", {std::string(16385, 'x')}}}, ff::Json{{"sources", ff::Json::array()}, {"more", 1}}})
        try { w.p->command("brokenSources.set", bad); check(false, "An invalid set was accepted"); }
        catch (const ff::Error& error) { check(error.code == "invalid_params", "An invalid set has the wrong code"); }
      check(w.skipped() == ff::Json({1}), "A refused set changes nothing");
      // The largest list, all but its last work broken.
      Names names;
      for (int i = 0; i < static_cast<int>(ff::max_playlist_items); ++i) names.push_back(std::to_string(i));
      w.broken(Names(names.begin(), names.end() - 1));
      w.cast(names);
      check(w.selected() == names.back() && w.skipped().size() == names.size() - 1, "The largest list resolves");
    }
    std::filesystem::remove_all(directory);
    std::cout << "Broken source tests passed\n";
    return 0;
  } catch (const std::exception& error) {
    std::filesystem::remove_all(directory);
    std::cerr << error.what() << '\n';
    return 1;
  }
}
