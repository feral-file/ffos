#include "ff/media_kind.hpp"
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
  // Fails the selected work until its recovery budget is gone. Attempt
  // `device_fault` is this device's doing.
  void exhaust(const ff::SourceFault& fault = {}, int device_fault = -1) {
    const auto work = p->desired()->index;
    for (int i = 0; i < 4 && p->desired()->index == work; ++i) { p->failed(p->desired()->id, "dead", i == device_fault ? ff::SourceFault{} : fault); later(5000); }
  }
  void online(bool value) { p->command("connectivity.set", {{"online", value}}); }
  ff::Json plays() const { return p->snapshot()["playOutcomes"]; }
  ff::Json skipped() const { return p->snapshot()["skippedIndices"]; }
};
using Names = std::vector<std::string>;
}

// Items whose source this player cannot load are passed over and reported; the
// rest of the list plays.
void unsupported_sources(const std::filesystem::path& directory) {
  const auto playlist = [](const std::vector<std::string>& sources) {
    auto list = ff::Json::array();
    for (const auto& source : sources) list.push_back({{"id", source}, {"source", source}, {"duration", 1}, {"contentRating", "general"}});
    return ff::Json{{"items", list}};
  };
  Wall w(directory);
  w.p->command("playback.replace", {{"playlist", playlist({"eth://a", url("b"), "file:///etc/passwd", url("d")})}});
  check(w.selected() == url("b"), "A cast opens on the first item it can load");
  check(w.skipped() == ff::Json({0, 2}), "Unsupported items are reported skipped");
  check(w.p->snapshot()["playlist"]["items"].size() == 4, "Unsupported items stay in the list");
  w.show(); w.later();
  check(w.selected() == url("d"), "Advance passes over an unsupported item");
  w.show(); w.later();
  check(w.selected() == url("b"), "Repeat wraps past an unsupported item");
  bool refused = false;
  try { w.p->command("playback.select", {{"index", 0}}); } catch (const ff::Error& error) { refused = error.code == "invalid_params"; }
  check(refused && w.selected() == url("b"), "An unsupported item cannot be selected");
  w.broken({"b", "d"}); w.later();
  check(w.selected() == url("b") || w.selected() == url("d"), "A broken work beats an unsupported one");
  std::string code;
  try { w.p->command("playback.replace", {{"playlist", playlist({"eth://a", "ftp://b"})}}); } catch (const ff::Error& error) { code = error.code; }
  check(code == "unsupported_source" && w.p->snapshot()["playlist"]["items"].size() == 4,
        "A list with nothing playable is refused and playback retained");
  for (const auto* method : {"boot.set", "schedule.set"}) {
    ff::Json params{{"playlist", playlist({"eth://a"})}};
    if (std::string(method) == "schedule.set") params["atMs"] = 99999999;
    code.clear();
    try { w.p->command(method, params); } catch (const ff::Error& error) { code = error.code; }
    check(code == "unsupported_source", "Nothing unplayable is saved for later");
  }
  // A refresh that rewrites every address to an unplayable one is refused, and
  // the work on screen stays.
  {
    Wall r(directory);
    r.cast({"a", "b"});
    const auto shown = r.show();
    auto items = playlist({"eth://a", "ftp://b"})["items"];
    items[0]["id"] = "a"; items[1]["id"] = "b";
    for (const bool timed : {false, true}) {
      ff::Json params{{"items", items}};
      if (timed) params["activationTimes"] = {nullptr, nullptr};
      code.clear();
      try { r.p->command("playback.update", params); } catch (const ff::Error& error) { code = error.code; }
      check(code == "unsupported_source" && r.selected() == "a" && r.p->desired()->id == shown,
            "A refresh with nothing playable keeps the work on screen");
    }
    // Nothing due yet and only the work on screen turned unplayable: it stays
    // until the next one is due.
    {
      auto later = items;
      later[1]["source"] = url("b");
      r.p->command("playback.update", {{"items", later}, {"activationTimes", {99999999999, 99999999999}}});
      check(r.selected() == "a" && r.p->desired() && r.p->desired()->id == shown,
            "An unplayable source alone never blanks the screen");
    }
    // A content rule still takes the work down.
    r.p->command("policy.set", {{"version", 1}, {"showMatureContent", false}, {"strictPersonal", false}, {"blockUnratedCurated", false}});
    items[0]["contentRating"] = "mature";
    r.p->command("playback.update", {{"items", items}});
    check(r.selected() != "a", "A blocked work is retired even with nothing to follow it");
  }
}

int main() {
  auto directory = std::filesystem::temp_directory_path() / ("ff-broken-" + ff::uuid());
  std::filesystem::create_directory(directory);
  try {
    unsupported_sources(directory);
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
      // Previous is a move to the item just before the current one.
      Wall w(directory);
      w.broken({"b"});
      w.cast({"a", "b", "c"}, 2);
      w.show();
      w.p->command("playback.select", {{"index", 1}});
      check(w.selected() == "a", "Previous passes over a broken work backward");
      w.show();
      w.p->command("playback.select", {{"index", 1}});
      check(w.selected() == "c", "Next passes over it forward");
      w.show();
      w.broken({"a", "b"});
      const auto shown = w.p->desired()->id;
      w.p->command("playback.select", {{"index", 1}});
      check(w.p->desired()->id == shown, "Previous with nothing playable behind stays");
      w.broken({"d"});
      w.cast({"a", "b", "c", "d"});
      w.show();
      w.p->command("playback.select", {{"index", 3}});
      check(w.selected() == "c", "Previous from the first work wraps");
      for (const int at : {0, 1}) {
        w.broken({at ? "a" : "b"});
        w.cast({"a", "b"}, at);
        const auto only = w.show();
        w.p->command("playback.select", {{"index", 1 - at}});
        check(w.p->desired()->id == only, "In a list of two the good work stays");
      }
    }
    {
      // Repeat off: Previous with only broken works behind never falls on one.
      Wall w(directory);
      w.p->command("playback.mode", {{"loop", "none"}});
      w.broken({"a"});
      w.cast({"a", "b", "c"}, 1);
      const auto shown = w.show();
      w.p->command("playback.select", {{"index", 0}});
      check(w.p->desired()->id == shown, "Previous at the start of the playable works stays");
    }
    {
      // Repeat off and an empty wall: the whole list is searched, good works
      // first, each once.
      Wall w(directory);
      w.p->command("playback.mode", {{"loop", "none"}});
      w.broken({"b"});
      w.cast({"b", "c"});
      check(w.selected() == "c", "Repeat off starts on the good work");
      w.exhaust();
      check(w.selected() == "b", "Repeat off tries an earlier broken work before a blank wall");
      w.show();
      check(w.p->visible() && w.p->visible()->item["id"] == "b", "The earlier work is on the wall");
      w.p->command("playback.stop", ff::Json::object());
      w.cast({"b", "a", "c"}, 2);
      w.exhaust();
      check(w.selected() == "a", "A good work goes before a broken one");
      w.exhaust(); w.exhaust();
      check(w.selected() == "b" && !w.p->visible(), "Every work had its turn once with repeat off");
      w.cast({"a", "c"});
      w.show(); w.later();
      w.exhaust();
      check(w.selected() == "c" && w.p->visible()->item["id"] == "a", "With a work on the wall repeat off does not wrap");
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
    const ff::SourceFault gone{"detect", "404"};
    {
      // One entry per finished play, naming its own work.
      Wall w(directory);
      check(w.plays() == ff::Json::array(), "playOutcomes is always present");
      w.online(true);
      w.cast({"a", "b", "c"});
      w.show(); w.later();
      for (int i = 0; i < 3; ++i) { w.p->failed(w.p->desired()->id, "dead", gone); w.p->failed(w.p->desired()->id, "again", gone); w.later(5000); }
      check(w.plays().size() == 1, "A failure that will be retried is not a finished play");
      w.p->failed(w.p->desired()->id, "dead", gone); w.later(5000);
      check(w.plays().size() == 2, "One bad mount is one entry");
      w.show();
      const auto plays = w.plays();
      check(plays.size() == 3, "A play that presents is an entry");
      for (int i = 0; i < 3; ++i) check(plays[i]["seq"] == i + 1 && plays[i]["source"] == url(Names{"a", "b", "c"}[i]), "An entry has the wrong work or sequence");
      check(plays[1]["ok"] == false && plays[1]["stage"] == "detect" && plays[1]["code"] == "404", "The failure keeps its evidence");
      check(plays[0]["ok"] == true && !plays[0].contains("mediaType"), "A web page's frame does not prove the work rendered");
      w.later(); w.show(); w.later(); w.exhaust(gone);
      check(w.plays().size() == 5 && w.plays()[4]["source"] == url("b") && w.plays()[4]["seq"] == 5, "The next round is a play of its own");
      w.start();
      check(w.plays() == ff::Json::array(), "A restarted player starts an empty list");
      w.online(true); w.show();
      check(w.plays().size() == 1 && w.plays()[0]["seq"] == 1, "A restarted player numbers from one");
    }
    {
      // Anything that may be this device's doing is reported as such.
      auto stage = [&](auto&& prepare, int device_fault = -1, const ff::SourceFault& fault = ff::SourceFault{"detect", "403"}) {
        Wall w(directory);
        w.online(true);
        w.cast({"a", "b"});
        prepare(w);
        w.exhaust(fault, device_fault);
        check(w.plays().size() == 1, "An exhausted work is one entry");
        return w.plays()[0]["stage"].get<std::string>();
      };
      auto nothing = [](Wall&) {};
      check(stage(nothing) == "detect", "A source that answered an error is named");
      check(stage(nothing, -1, {}) == "other", "An unexplained failure is not the source's");
      for (int attempt = 0; attempt < 4; ++attempt) check(stage(nothing, attempt) == "other", "One device failure clears the source");
      check(stage([](Wall& w) { w.online(false); }) == "other", "An offline failure is not the source's");
      check(stage([](Wall& w) { w.p->command("health.set", {{"serviceFailure", true}}); }) == "other", "A failure during a service hold is not the source's");
      Wall w(directory);
      w.cast({"a", "b"});
      w.later(16000);
      w.exhaust(gone);
      check(w.plays()[0]["stage"] == "other", "Assumed connectivity is not evidence");
      w.online(true);
      w.exhaust(gone);
      check(w.plays().size() == 2 && w.plays()[1]["stage"] == "detect", "A device failure does not clear the next play");
    }
    {
      // A decoded frame carries its media type, however soon it presents.
      Wall w(directory);
      w.online(true);
      w.p->command("playback.replace", {{"playlist", {{"items", {{{"id", "p"}, {"source", url("p.png")}, {"duration", 1}}, {{"id", "v"}, {"source", url("v.mp4")}, {"duration", 1}}, {{"id", "w"}, {"source", url("w")}}}}}}});
      for (const bool native : {true, true, false}) {
        const auto id = w.p->desired()->id;
        if (native) w.p->media_status(id, {{"backend", "native-media"}});
        w.p->committed(id); w.later(600); w.p->presented(id); w.later(401);
        // A fresh sample of the outgoing work must not hold back the next one's.
        if (native) w.p->media_status(id, {{"backend", "native-media"}});
        w.later(600);
      }
      const auto plays = w.plays();
      check(plays.size() == 3 && plays[0]["mediaType"] == "image" && plays[1]["mediaType"] == "video" && !plays[2].contains("mediaType"), "Media types are wrong");
    }
    {
      // Bounded by count and by source size.
      Wall w(directory);
      w.cast({"a", "b"});
      for (int i = 0; i < 40; ++i) { w.show(); w.later(); }
      check(w.plays().size() == 32 && w.plays()[0]["seq"] == 9 && w.plays()[31]["seq"] == 40, "The newest 32 plays are kept");
      w.p->command("playback.replace", {{"playlist", {{"items", {{{"id", "big"}, {"source", "data:text/html," + std::string(5000, 'x')}}}}}}});
      w.show();
      check(w.plays()[31]["seq"] == 40, "A huge inline source is left out");
    }
    for (const int status : {400, 401, 403, 404, 410, 451}) check(ff::source_refused(status), "A refusal was missed");
    for (const int status : {0, 200, 301, 405, 408, 416, 429, 500, 502, 503, 504}) check(!ff::source_refused(status), "Not a refusal of the work");
    check(ff::refused_status("HTTP error 404\n") == "404" && ff::refused_status("http: HTTP error 403 Forbidden") == "403", "A refusal line has a status");
    for (const auto* log : {"", "HTTP error ", "HTTP error 40", "HTTP error 502", "Connection refused", "HTTP error 4x4"})
      check(ff::refused_status(log).empty(), "Only a refusal line has a status");
    check(ff::web_page_reply("Mime-type: 'text/html'\n") && !ff::web_page_reply("Mime-type: 'video/mp4'\n") && !ff::web_page_reply("text/html"), "A web page reply is misread");
    std::filesystem::remove_all(directory);
    std::cout << "Broken source tests passed\n";
    return 0;
  } catch (const std::exception& error) {
    std::filesystem::remove_all(directory);
    std::cerr << error.what() << '\n';
    return 1;
  }
}
