#include <fstream>
#include "ff/playback.hpp"
#include "ff/media_kind.hpp"
#include <algorithm>
#include <filesystem>
#include <functional>
#include <iostream>
#include <memory>
#include <set>

namespace {
void check(bool condition,const char* reason){if(!condition)throw std::runtime_error(reason);}
ff::Json playlist(){return {{"items",{{{"source","https://example.org/work"},{"duration",0}}}}};}
void check_delayed_network_policy(const std::filesystem::path& directory) {
  auto root = directory / "delayed";
  std::filesystem::create_directory(root);
  auto path = (root / "playback.sqlite").string();
  {
    ff::Store store(path);
    ff::Playback p(store);
    auto timed = playlist();
    timed["items"][0]["duration"] = 10;
    timed["items"].push_back({{"source", "https://example.org/delayed"}, {"duration", 0}});
    p.tick(1000, 1000);
    p.command("connectivity.set", {{"online", true}});
    p.command("playback.replace", {{"playlist", timed}});
    auto first = p.desired()->id;
    p.committed(first);
    p.presented(first);
    // The scheduler advances without another controller command.
    p.tick(11000, 11000);
    check(p.desired()->index == 1 && p.desired()->id != first, "Delayed work needs its own worker");
    auto second = p.desired()->id;
    p.committed(second);
    p.presented(second);
    p.command("playback.sleep", {{"sleeping", true}});
    p.command("playback.sleep", {{"sleeping", false}});
    check(p.desired() && !p.global_policy().at("localNetwork"), "Wake cannot grant LAN");
    p.command("connectivity.set", {{"online", false}});
    check(!p.online() && p.desired()->id != second, "Offline transition replaces online work");
  }
  std::ofstream(root / "global-policy.json") << R"({"localNetwork":true,"gamepad":true})";
  ff::Store store(path);
  ff::Playback restored(store);
  check(restored.desired() && restored.desired()->index == 1, "Restart restores delayed work");
  check(!restored.global_policy().at("localNetwork") && restored.global_policy().at("gamepad"),
        "Restart ignores stale LAN permission without dropping unrelated grants");
}


void check_memory_limit(const std::filesystem::path& directory) {
  ff::Store store((directory / "memory.sqlite").string());
  ff::Playback p(store);
  auto works = playlist();
  works["items"].push_back(works["items"][0]);
  p.tick(1000, 1000);
  p.command("playback.replace", {{"playlist", works}});
  p.command("playback.mode", {{"loop", "one"}});
  auto first = p.desired()->id;
  p.committed(first);
  p.presented(first);
  p.failed(first, "Memory limit", {}, ff::Playback::Failure::memory_limit);
  auto recovery = p.snapshot()["recovery"];
  check(p.memory_limited() && !p.visible() && recovery["attempt"] == 0 &&
        recovery["exhausted"] == true && recovery["pending"] == false, "Memory failures are terminal");
  p.tick(5999, 5999);
  check(p.desired()->id == first && p.desired()->stage == "failed", "Keep the memory notice for five seconds");
  p.tick(6000, 6000);
  check(p.desired()->index == 1 && !p.memory_limited(), "Skip even in repeat-one mode");
  p.failed(first, "Late measurement", {}, ff::Playback::Failure::memory_limit);
  check(p.desired()->stage == "loading" && !p.memory_limited(), "Old measurement must not affect same-URL replacement");

  p.command("playback.replace", {{"playlist", playlist()}});
  auto single = p.desired()->id;
  p.failed(single, "Memory limit", {}, ff::Playback::Failure::memory_limit);
  p.tick(66000, 66000);
  check(p.desired()->id == single && p.memory_limited(), "Hold a single work without restarting it");
  p.command("playback.refresh", ff::Json::object());
  check(p.desired()->id != single && !p.memory_limited(), "Refresh permits a new memory policy");
}

void check_offline_slot_timing(const std::filesystem::path& directory) {
  ff::Store store((directory / "offline-slot.sqlite").string());
  ff::Playback p(store);
  auto timed = playlist();
  timed["items"][0]["duration"] = 10;
  timed["items"].push_back({{"source", "https://example.org/next"}, {"duration", 10}});
  auto tick = [&](int64_t now) { p.tick(now, now); };
  auto present = [&] {
    auto id = p.desired()->id;
    p.committed(id);
    p.presented(id);
    return id;
  };
  auto connectivity = [&](bool online) {
    p.command("connectivity.set", {{"online", online}});
  };

  tick(1000);
  connectivity(true);
  p.command("playback.replace", {{"playlist", timed}});
  const auto original = present();
  tick(5000);
  connectivity(false);
  const auto replacement = p.desired()->id;
  check(replacement != original && p.visible() && p.visible()->id == original,
        "Going offline must replace the renderer and retain the outgoing frame");
  check(!p.offline_playback_degraded(), "Healthy retained artwork must not show an offline error");
  tick(6000);
  p.command("playback.pause", {{"paused", true}});
  p.failed(replacement, "Remote source unavailable");
  check(p.offline_playback_degraded(), "A failed load while offline must show the network warning");
  tick(13000);
  check(p.desired()->index == 0, "Offline retries must respect pause");
  check(p.offline_playback_degraded(), "Retrying a failed offline load must keep the warning visible");
  p.command("playback.pause", {{"paused", false}});
  tick(17999);
  check(p.desired()->index == 0, "Pause must extend the original slot deadline");
  tick(18000);
  check(p.desired()->index == 1, "A previously displayed slot must advance on time through offline retries");
  p.failed(replacement, "Late failure from first slot");
  check(!p.offline_playback_degraded(), "An old failure must not label the next slot");
  tick(29000);
  check(p.desired()->index == 1, "A slot that never reached the panel must get its own recovery window");
  p.failed(p.desired()->id, "Remote source unavailable");
  check(p.offline_playback_degraded(), "The next failed artwork must show the network warning");
  connectivity(true);
  check(!p.offline_playback_degraded(), "The network warning must clear on reconnection");
  p.failed(p.desired()->id, "Decoder error while online");
  check(!p.offline_playback_degraded(), "Online failures must keep their own artwork error");

  tick(30000);
  p.command("playback.select", {{"index", 0}});
  present();
  tick(32000);
  p.command("playback.pause", {{"paused", true}});
  tick(33000);
  connectivity(false);
  tick(34000);
  present();
  check(!p.offline_playback_degraded(), "Successful offline replay must keep displaying without a warning");
  tick(35000);
  p.command("playback.pause", {{"paused", false}});
  tick(42999);
  check(p.desired()->index == 0, "A successful offline reload must not shorten the slot");
  tick(43000);
  check(p.desired()->index == 1, "Reloading while paused must preserve the original slot plus paused time");

  tick(50000);
  connectivity(true);
  p.command("playback.select", {{"index", 0}});
  p.command("playback.mode", {{"loop", "one"}});
  const auto retained = present();
  tick(51000);
  connectivity(false);
  for (const int64_t time : {51000, 52000, 54000, 58000}) {
    tick(time);
    p.failed(p.desired()->id, "Immediate offline cache miss");
  }
  tick(59999);
  check(p.visible() && p.visible()->id == retained && p.desired()->index == 0,
        "Fast failures must leave the visible artwork in its slot until the deadline");
  tick(60000);
  check(p.desired()->index == 1, "An exhausted replacement must skip at the deadline even in repeat-one");

  for (const auto& source : {std::string("data:image/png;base64,AA=="),
                             std::string("file://") + ff::local_artworks + "missing.png"}) {
    auto local = playlist();
    local["items"][0]["source"] = source;
    p.command("playback.replace", {{"playlist", local}});
    p.failed(p.desired()->id, "Local artwork unavailable");
    check(!p.offline_playback_degraded(), "Known local artwork errors must remain visible while offline");
  }
}
}
// A work read by its IPFS address can take minutes to arrive. The art on screen
// stays, works that are ready go first, and waiting is never a failed load.
void check_waiting_for_local_copies(const std::filesystem::path& directory) {
  ff::Store store((directory / "local-wait.sqlite").string());
  ff::Playback p(store);
  std::set<std::string> stored;
  p.set_local_ready([&](const std::string& source) { return stored.contains(source); });
  auto tick = [&](int64_t now) { p.tick(now, now); };
  auto local = [](const std::string& name) { return "https://" + name + ".ipfs.invalid/"; };
  auto item = [&](const std::string& name) {
    return ff::Json{{"source", "https://ipfs.io/ipfs/" + name}, {"ffLocalSource", local(name)}, {"duration", 10}};
  };
  // What the host does each time it looks for the selected work.
  auto look = [&] {
    const auto id = p.desired()->id;
    if (!stored.contains(ff::loaded_item(p.desired()->item)["source"])) { p.awaiting_local(id); return false; }
    p.local_found(id);
    p.committed(id);
    p.presented(id);
    return true;
  };
  tick(0);
  p.command("connectivity.set", {{"online", true}});
  p.command("playback.replace", {{"playlist", {{"items", {item("a"), item("b"), item("c")}}}}});
  check(p.desired()->item["source"] == "https://ipfs.io/ipfs/a", "A work keeps its own source");
  stored.insert(local("a"));
  check(look(), "A stored work plays at once");
  const auto first = p.visible()->id;
  tick(10000);
  check(p.desired()->index == 1 && !look() && p.awaiting_local(), "The next work waits for its copy");
  for (int64_t now = 11000; now <= 130000; now += 1000) { tick(now); look(); }
  check(p.desired()->index == 1 && p.desired()->stage == "loading" && p.visible() && p.visible()->id == first,
        "With nothing else ready the art on screen stays and no load deadline fires");
  stored.insert(local("c"));
  tick(140000);
  check(p.desired()->index == 2 && p.visible()->id == first, "A work that is ready goes ahead of one that is not");
  check(look() && !p.awaiting_local(), "The ready work is shown");
  stored.insert(local("b"));
  tick(150000); check(look() && p.desired()->index == 0, "The order goes on");
  tick(160000); check(look() && p.desired()->index == 1, "And comes round to the work that was not ready");

  p.command("playback.replace", {{"playlist", {{"items", {item("lost")}}}}});
  check(!look(), "A lone work waits");
  tick(400000); look();
  tick(470000);
  check(p.desired()->stage == "failed" && p.snapshot()["recovery"]["lastError"].get<std::string>().find("IPFS") != std::string::npos,
        "After five minutes with nothing to show the viewer is told");
  for (int64_t now = 471000; now < 2400000; now += 1000) { tick(now); if (p.desired()->stage == "loading") look(); }
  check(p.desired()->stage == "failed", "The retries end");
  stored.insert(local("lost"));
  tick(2406000);
  check(p.desired()->stage == "loading" && look(), "It plays when it arrives after all");

  // Both give up with neither here. Whichever arrives first plays, though the
  // list stopped on the other.
  for (const auto* loop : {"playlist", "none"}) {
    int64_t now = 3000000;
    if (std::string(loop) == "none") now = 8000000;
    tick(now);
    const auto a = std::string("late-a-") + loop, b = std::string("late-b-") + loop;
    p.command("playback.replace", {{"playlist", {{"items", {item(a), item(b)}}}}});
    p.command("playback.mode", {{"loop", loop}});
    for (const auto end = now + 3000000; now < end; now += 1000) {
      tick(now);
      if (p.desired()->stage == "loading") look();
    }
    check(p.desired()->stage == "failed", "Both works are given up on");
    const bool on_b = p.desired()->index == 1;
    stored.insert(local(on_b ? a : b));
    tick(now += 6000);
    check(p.desired()->index == (on_b ? 0 : 1) && p.desired()->stage == "loading" && look(),
          "The other work plays when its copy arrives");
  }

  // A refresh can drop works that were given up on. What is left still plays
  // when it arrives, wherever it moved to.
  {
    int64_t now = 13000000;
    tick(now);
    p.command("playback.mode", {{"loop", "playlist"}});
    p.command("playback.replace", {{"playlist", {{"items", {item("gone"), item("left")}}}}});
    for (const auto end = now + 3000000; now < end; now += 1000) {
      tick(now);
      if (p.desired()->stage == "loading") look();
    }
    check(p.desired()->stage == "failed", "Both works are given up on before the refresh");
    p.command("playback.update", {{"items", {item("left")}}});
    for (const auto end = now + 1500000; now < end; now += 1000) {
      tick(now);
      if (p.desired()->stage == "loading") look();
    }
    check(p.desired()->index == 0 && p.desired()->item["source"] == "https://ipfs.io/ipfs/left", "The refreshed list is in force");
    stored.insert(local("gone"));
    stored.insert(local("left"));
    tick(now += 6000);
    check(p.desired()->stage == "loading" ? look() : false, "The remaining work plays when it arrives");
  }

  // A work controld judged broken is passed over while another waits, as
  // select() would pass it over.
  {
    int64_t now = 20000000;
    tick(now);
    p.command("playback.mode", {{"loop", "playlist"}});
    stored.insert(local("ok-1"));
    stored.insert(local("bad"));
    stored.insert(local("ok-2"));
    p.command("playback.replace", {{"playlist", {{"items", {item("ok-1"), item("slow"), item("bad"), item("ok-2")}}}}});
    p.command("brokenSources.set", {{"sources", {"https://ipfs.io/ipfs/bad"}}});
    check(look(), "The first work plays");
    tick(now += 10000);
    check(p.desired()->index == 1 && !look(), "The next work waits for its copy");
    for (const auto end = now + 20000; now < end; now += 1000) { tick(now); if (p.desired()->index == 1) look(); }
    check(p.desired()->index == 3, "A ready work goes first, and the broken one is passed over");
  }

  auto refused = [&](ff::Json value) {
    auto bad = item("x");
    bad["ffLocalSource"] = std::move(value);
    try { p.command("playback.replace", {{"playlist", {{"items", {bad}}}}}); } catch (const ff::Error&) { return true; }
    return false;
  };
  check(refused("https://example.org/") && refused(7) && refused("https://a.onchfs.invalid/"),
        "Only an IPFS copy can stand in for a source");
}

// The player with a host that loads whatever the store holds, one look a second.
struct WaitingPlayer {
  ff::Store store;
  ff::Playback p;
  std::set<std::string> stored;
  int64_t now = 0;
  bool told = false;       // An error was up at some point.
  std::vector<int> shown;  // Every work that reached the screen.
  explicit WaitingPlayer(const std::filesystem::path& file) : store(file.string()), p(store) {
    p.set_local_ready([this](const std::string& source) { return stored.contains(source); });
    p.tick(0, 0);
    p.command("connectivity.set", {{"online", true}});
  }
  static ff::Json item(const std::string& name, double duration = 0) {
    return {{"id", name}, {"source", "https://ipfs.io/ipfs/" + name}, {"ffLocalSource", local(name)}, {"duration", duration}};
  }
  static std::string local(const std::string& name) { return "https://" + name + ".ipfs.invalid/"; }
  void cast(ff::Json items, int index = 0, const char* loop = "playlist") {
    p.command("playback.mode", {{"loop", loop}});
    p.command("playback.replace", {{"playlist", {{"items", std::move(items)}}}, {"index", index}});
    look();
  }
  void select(int index) { p.command("playback.select", {{"index", index}}); look(); }
  void arrive(const std::string& name) { stored.insert(local(name)); }
  void look() {
    if (!p.desired() || p.desired()->stage != "loading") return;
    const auto id = p.desired()->id;
    if (!stored.contains(ff::loaded_item(p.desired()->item)["source"])) { p.awaiting_local(id); return; }
    p.local_found(id);
    p.committed(id);
    p.frame_ready(id);
    if (!p.overlay().is_null()) return;
    p.presented(id);
    shown.push_back(p.visible()->index);
  }
  void run(int64_t seconds) {
    for (const auto end = now + seconds * 1000; now < end;) {
      now += 1000;
      p.tick(now, now);
      look();
      told |= !p.recovery_error().empty() || !p.presentation_failure().is_null();
    }
  }
  std::string on_screen() const { return p.visible() ? p.visible()->item.value("id", "") : ""; }
};
// The work the viewer asked for comes on once it is there, whatever took its
// place meanwhile.
void check_wanted_work(const std::filesystem::path& directory) {
  int file = 0;
  const auto player = [&] { return std::make_unique<WaitingPlayer>(directory / ("wanted-" + std::to_string(file++) + ".sqlite")); };
  const auto item = [](const char* name, double duration = 0) { return WaitingPlayer::item(name, duration); };
  for (const auto* loop : {"playlist", "none", "one"}) {
    auto w = player();
    w->arrive("a"); w->arrive("c");
    w->cast({item("a"), item("b"), item("c")}, 0, loop);
    w->select(1);
    w->run(60);
    check(w->on_screen() == "c", "Another ready work plays while the selected one is fetched");
    w->run(3600);
    w->arrive("b");
    w->run(6);
    check(w->on_screen() == "b", "The selected work is shown once its copy lands");
    const auto kept = w->p.visible()->id;
    w->run(3600);
    check(w->p.visible()->id == kept && !w->told, "And it keeps the screen");

    w = player();
    w->arrive("b");
    w->cast({item("a", 10), item("b", 10)}, 0, loop);
    w->run(100);
    check(w->on_screen() == "b", "A ready work plays while the opening one is fetched");
    w->arrive("a");
    w->run(6);
    check(w->on_screen() == "a", "The opening work of a cast is shown once its copy lands");
    w->run(300);
    check(w->on_screen() == "a" || std::string(loop) != "one", "Repeat one repeats the work the viewer chose");
    // Shown once, it has no claim left: the order goes on without jumps.
    for (size_t i = 2; std::string(loop) == "playlist" && i < w->shown.size(); ++i)
      check(w->shown[i] != w->shown[i - 1], "The order goes on without jumps");
  }
  // A newer action of the viewer forgets it.
  const std::vector<std::pair<const char*, std::function<void(WaitingPlayer&)>>> newer = {
      {"a selection", [&](WaitingPlayer& w) { w.select(0); }},
      {"selecting the work on screen", [&](WaitingPlayer& w) { w.select(2); }},
      {"a cast", [&](WaitingPlayer& w) { w.cast({item("a"), item("b"), item("c")}); }},
      {"the same cast again on the work on screen", [&](WaitingPlayer& w) { w.cast({item("a"), item("b"), item("c")}, 2); }},
      {"stop", [&](WaitingPlayer& w) { w.p.command("playback.stop", ff::Json::object()); }},
      {"repeat one on the work on screen", [&](WaitingPlayer& w) { w.p.command("playback.mode", {{"loop", "one"}}); }}};
  for (const auto& [name, act] : newer) {
    auto w = player();
    w->arrive("a"); w->arrive("c");
    w->cast({item("a"), item("b"), item("c")});
    w->select(1);
    w->run(30);
    check(w->on_screen() == "c", "The ready work plays");
    act(*w);
    w->run(30);
    w->arrive("b");
    w->run(600);
    check(w->on_screen() != "b", name);
  }
  {
    // A work the order reached by itself waits for the order.
    auto w = player();
    w->arrive("a"); w->arrive("c");
    w->cast({item("a", 10), item("b"), item("c")});
    w->run(60);
    check(w->on_screen() == "c", "The ready work goes first");
    w->arrive("b");
    w->run(600);
    check(w->on_screen() == "c", "Automatic advancing leaves nothing to jump back to");
  }
  {
    // Pause, an overlay and sleep hold it back; none of them forgets it.
    auto w = player();
    w->arrive("a"); w->arrive("c");
    w->cast({item("a"), item("b"), item("c")});
    w->select(1);
    w->run(30);
    w->p.command("playback.pause", {{"paused", true}});
    w->arrive("b");
    w->run(600);
    check(w->on_screen() == "c", "A paused work is not replaced");
    w->p.command("overlay.set", {{"owner", "pairing"}, {"state", "pairing_code"}, {"fields", {{"pairingCode", "123"}}}});
    w->p.command("playback.pause", {{"paused", false}});
    w->run(600);
    check(w->on_screen() == "c", "Nothing changes behind a panel");
    w->p.command("playback.sleep", {{"sleeping", true}});
    w->p.command("overlay.set", {{"owner", "pairing"}, {"state", "hidden"}});
    w->run(600);
    check(!w->p.visible(), "Sleep shows nothing");
    w->p.command("playback.sleep", {{"sleeping", false}});
    w->run(10);
    check(w->on_screen() == "b", "The selected work is shown after all");
  }
  {
    // Neither a blocked nor a broken work comes back.
    for (const bool blocked : {true, false}) {
      auto w = player();
      w->arrive("a"); w->arrive("c");
      auto b = item("b");
      b["contentRating"] = "mature";
      w->p.command("policy.set", {{"version", 1}, {"showMatureContent", true}, {"strictPersonal", false}, {"blockUnratedCurated", false}});
      w->cast({item("a"), b, item("c")});
      w->select(1);
      w->run(30);
      if (blocked) w->p.command("policy.set", {{"version", 1}, {"showMatureContent", false}, {"strictPersonal", false}, {"blockUnratedCurated", false}});
      else w->p.command("brokenSources.set", {{"sources", {"https://ipfs.io/ipfs/b"}}});
      w->arrive("b");
      const auto kept = w->p.visible()->id;
      w->run(600);
      check(w->p.visible()->id == kept, "A work that may not play does not return");
    }
  }
  {
    // A refresh moves it, and a copy that does not load is tried once.
    auto w = player();
    w->arrive("a"); w->arrive("c");
    w->cast({item("a"), item("b"), item("c")});
    w->select(1);
    w->run(30);
    w->p.command("playback.update", {{"items", {item("new"), item("c"), item("a"), item("b")}}});
    w->run(30);
    check(w->on_screen() == "c", "The refresh keeps the work on screen");
    w->arrive("b");
    w->now += 6000;
    w->p.tick(w->now, w->now);
    check(w->p.desired()->item["id"] == "b", "The selected work is found where the refresh put it");
    for (int i = 0; i < 4; ++i) {
      if (w->p.desired()->stage == "loading") w->p.failed(w->p.desired()->id, "Decoder terminated");
      w->now += 8000;
      w->p.tick(w->now, w->now);
    }
    w->look();
    check(w->on_screen() != "b", "A work that does not load gives way");
    w->shown.clear();
    w->run(600);
    check(std::find(w->shown.begin(), w->shown.end(), 3) == w->shown.end(), "And does not come back");
  }
}
// Waiting never costs the good work on screen its place, however long it takes.
void check_waiting_behind_good_art(const std::filesystem::path& directory) {
  int file = 0;
  const auto player = [&] { return std::make_unique<WaitingPlayer>(directory / ("behind-" + std::to_string(file++) + ".sqlite")); };
  const auto item = [](const char* name, double duration = 0) { return WaitingPlayer::item(name, duration); };
  for (const auto* loop : {"playlist", "none"}) {
    auto w = player();
    w->arrive("a");
    w->cast({item("a", 10), item("b", 10), item("c", 10)}, 0, loop);
    const auto good = w->p.visible()->id;
    w->run(86400);
    check(!w->told, "No error covers the one work that plays, in a whole day");
    check(w->p.visible() && w->p.visible()->id == good && w->shown.size() == 1, "Its renderer is not restarted");
    w->arrive("c");
    w->run(6);
    check(w->on_screen() == "c", "A missing work plays when it lands");
    w->arrive("b");
    w->run(60);
    check(!w->told && (std::string(loop) == "none" || std::set<int>(w->shown.begin(), w->shown.end()).size() == 3),
          "And the list goes on");
  }
  {
    // A pause or a panel does not make waiting an error either.
    auto w = player();
    w->arrive("a");
    w->cast({item("a", 10), item("b", 10)});
    w->run(12);
    w->p.command("playback.pause", {{"paused", true}});
    w->run(3600);
    w->p.command("playback.pause", {{"paused", false}});
    w->p.command("overlay.set", {{"owner", "pairing"}, {"state", "pairing_code"}, {"fields", {{"pairingCode", "123"}}}});
    w->run(3600);
    check(!w->told && w->on_screen() == "a" && w->shown.size() == 1, "The paused work stays uncovered");
  }
  {
    // A short outage of the store does not leave its error over the art.
    auto w = player();
    w->arrive("a");
    w->cast({item("a", 10), item("b", 10)});
    w->run(12);
    w->p.failed(w->p.desired()->id, "Timed out resolving artwork cache mode");
    w->run(5);
    w->told = false;
    w->run(3600);
    check(!w->told && w->on_screen() == "a", "Waiting again ends the earlier failure");
  }
  {
    // The video on screen ended when the next work was selected. It plays on.
    for (const bool ends_first : {true, false}) {
      auto w = player();
      std::vector<std::string> rewound;
      w->p.set_seek_handler([&](const std::string& id, double seconds) { check(seconds == 0, "To the start"); rewound.push_back(id); });
      w->arrive("a");
      auto video = item("a", ends_first ? 0 : 10);
      video["display"] = {{"loop", false}};
      w->cast({video, item("b")});
      const auto good = w->p.visible()->id;
      if (!ends_first) w->run(12);
      w->p.ended(good);
      w->run(30);
      check(w->p.desired()->index == 1 && rewound == std::vector{good}, "A video that ended behind a waiting work plays again");
      w->p.ended(good);
      w->run(2);
      check(rewound.size() == 2 && w->p.visible()->id == good && !w->told, "Every time, on the same renderer");
    }
  }
  {
    // One that cannot seek is loaded again, and the work the viewer picked
    // still comes when its copy does.
    auto w = player();
    w->p.set_seek_handler([](const std::string&, double) { throw ff::Error("unavailable", "Not seekable"); });
    w->arrive("a");
    auto video = item("a", 0);
    video["display"] = {{"loop", false}};
    w->cast({video, item("b")});
    w->run(12);
    w->p.command("playback.select", {{"index", 1}});
    const auto first = w->p.visible()->id;
    w->p.ended(first);
    w->run(30);
    check(w->on_screen() == "a" && w->p.visible()->id != first && !w->told, "An ended video that cannot seek is loaded again");
    w->arrive("b");
    w->run(10);
    check(w->on_screen() == "b", "The picked work follows once its copy lands");
  }
  {
    // Nor does the picked work come back from the old list once a refresh has
    // dropped it, though its copy lands before the refresh applies.
    auto w = player();
    w->arrive("a"); w->arrive("c"); w->arrive("d");
    w->cast({item("a", 60), item("b", 0), item("c", 60)});
    w->p.command("playback.select", {{"index", 1}});
    w->run(20);
    check(w->on_screen() == "c", "A ready work plays meanwhile");
    w->p.command("playback.update", {{"items", {item("d", 60)}}});
    w->arrive("b");
    w->run(90);
    check(w->on_screen() == "d", "The refreshed list plays, not the work it dropped");
  }
  {
    // A refresh that drops the waiting work is not held up by it.
    auto w = player();
    w->arrive("a"); w->arrive("d");
    w->cast({item("a", 10), item("b", 10)});
    w->run(12);
    w->p.command("playback.pause", {{"paused", true}});
    w->p.command("playback.update", {{"items", {item("a", 10), item("d")}}});
    const auto kept = w->p.visible()->id;
    w->run(60);
    check(w->p.visible()->id == kept, "A paused work waits to be refreshed");
    w->p.command("playback.pause", {{"paused", false}});
    w->run(60);
    check(w->on_screen() == "d", "The refreshed list plays");
  }
  {
    // Nothing to show: the viewer is told, and whatever lands first plays,
    // though it had been given up on and another work waits.
    auto w = player();
    w->cast({item("a"), item("b"), item("c")});
    w->run(290);
    check(!w->told, "Five minutes are allowed");
    w->run(20);
    check(w->told, "With nothing to show the viewer is told");
    while (w->p.desired()->index != 2) w->run(1);
    w->run(30);
    w->arrive("b");
    w->run(20);
    check(w->on_screen() == "b", "A work given up on plays when it lands");
  }
  {
    // Repeat off, and the ready work is before the one that is missing.
    auto w = player();
    w->arrive("a");
    w->cast({item("a"), item("b")}, 1, "none");
    w->run(30);
    check(w->on_screen() == "a" && !w->told, "Any ready work is better than an empty wall");
  }
}

int main(){
  auto directory=std::filesystem::temp_directory_path()/("ff-recovery-test-"+ff::uuid());
  std::filesystem::create_directory(directory);
  try{
    check_waiting_for_local_copies(directory);
    check_wanted_work(directory);
    check_waiting_behind_good_art(directory);
    ff::Store store((directory/"state.sqlite").string());ff::Playback p(store);
    auto expect_no_artwork=[&]{
      auto before=p.snapshot();bool refused=false;
      try{p.command("playback.refresh",ff::Json::object());}catch(const ff::Error& e){refused=e.code=="no_artwork";}
      check(refused&&p.snapshot()==before,"Refresh without artwork must reject without changing state");
    };
    expect_no_artwork();
    p.tick(0,0);p.command("playback.replace",{{"playlist",playlist()}});
    auto covered=p.desired()->id;p.committed(covered);p.frame_ready(covered);
    p.command("overlay.set",{{"owner","setup"},{"state","joining"}});p.tick(120000,120000);
    check(p.desired()->id==covered&&p.desired()->stage=="committed"&&!p.visible(),"Ready artwork covered by setup must not time out or claim presentation");
    check(p.state()["history"].empty(),"Covered artwork must not enter history");
    check(p.media_paused(covered),"Incoming media must wait for uncovered presentation");
    p.command("overlay.set",{{"owner","setup"},{"state","ready"}});p.presented(covered);
    check(p.visible()&&p.state()["history"].size()==1,"Uncovering captured artwork must permit presentation");
    check(!p.media_paused(covered),"Presentation must release initial media hold");
    auto short_media=playlist();short_media["items"][0]["display"]={{"loop",false}};
    short_media["items"].push_back({{"source","https://example.org/next"},{"duration",0}});
    p.command("playback.replace",{{"playlist",short_media}});auto early=p.desired()->id;
    p.committed(early);p.frame_ready(early);p.ended(early);p.tick(120001,120001);
    check(p.desired()->id==early,"Early EOS must wait for first uncovered presentation");
    p.presented(early);p.tick(120002,120002);
    check(p.desired()->id!=early&&p.desired()->index==1,"Retained EOS must progress after presentation");
    auto next=p.desired()->id;p.committed(next);p.presented(next);p.ended(early);p.tick(120003,120003);
    check(p.desired()->id==next,"Retired EOS must not advance the replacement");
    p.command("playback.replace",{{"playlist",playlist()}});covered=p.desired()->id;p.committed(covered);p.tick(181001,181001);
    check(p.desired()->stage=="failed","Navigation without captured frame must still time out");
    int releases=0;p.set_input_handler([&](const ff::Json& e){if(e["kind"]=="releaseAll")++releases;});
    p.tick(1000,1000);p.command("playback.replace",{{"playlist",playlist()}});
    const auto generation=p.generation();const auto instance=p.instance();
    auto failed=p.desired()->id;p.committed(failed);p.presented(failed);
    p.failed(failed,"Decoder terminated");auto revision=p.revision();
    p.failed(failed,"Duplicate callback");check(p.revision()==revision,"Duplicate failure must not consume retries");
    check(!p.visible()&&releases>0,"Failed target must release input and presentation");
    int64_t now=1000;
    for(int attempt=1;attempt<=3;++attempt){
      const int delay=1000<<(attempt-1);
      p.tick(now+delay-1,now+delay-1);check(p.desired()->id==failed,"Recovery must respect backoff");
      now+=delay;p.tick(now,now);
      auto current=p.desired()->id;
      check(current!=failed&&p.desired()->stage=="loading","Retry must create a distinct loading occurrence");
      check(p.instance()==instance&&p.generation()==generation,"Renderer recovery must retain host and playlist generation");
      p.committed(failed);p.presented(failed);p.failed(failed,"Late failure");
      check(p.desired()->id==current&&p.desired()->stage=="loading"&&!p.visible(),"Late callbacks must not affect replacement");
      // Brief successful frames must not replenish the retry budget.
      p.committed(current);p.presented(current);p.failed(current,"Decoder terminated");failed=current;
    }
    p.tick(now+120000,now+120000);
    check(p.desired()->id==failed&&p.desired()->stage=="failed","Repeated failures must stop after three retries");
    check(p.snapshot()["recovery"]["exhausted"]==true,"Exhaustion must reach protocol clients");
    p.command("playback.refresh",ff::Json::object());auto manual=p.desired()->id;
    check(manual!=failed&&p.snapshot()["recovery"]["attempt"]==0,"Explicit refresh must begin a new recovery budget");
    p.failed(manual,"Temporary load failure");p.command("playback.sleep",{{"sleeping",true}});
    p.tick(now+130000,now+130000);check(!p.desired(),"Sleep must cancel pending renderer recovery");
    p.command("playback.sleep",{{"sleeping",false}});manual=p.desired()->id;p.failed(manual,"Temporary failure");
    p.tick(now+131000,now+131000);manual=p.desired()->id;p.committed(manual);p.presented(manual);
    p.tick(now+191000,now+191000);
    check(p.snapshot()["recovery"]["attempt"]==0,"Sixty seconds of presentation must restore the recovery budget");
    p.failed(manual,"Later independent failure");p.command("playback.stop",ff::Json::object());
    p.tick(now+200000,now+200000);check(!p.desired(),"Stop must cancel pending recovery");
    p.command("playback.replace",{{"playlist",playlist()}});auto outgoing=p.desired()->id;
    p.committed(outgoing);p.presented(outgoing);
    auto replacement=playlist();replacement["items"][0]["id"]="replacement-work";
    p.command("playback.replace",{{"playlist",replacement}});auto incoming=p.desired()->id;
    auto before_release=releases;p.failed(outgoing,"Outgoing renderer terminated");
    check(!p.visible()&&releases>before_release,"Failed outgoing artwork must retire and release its input");
    check(p.desired()->id==incoming&&p.desired()->stage=="loading","Outgoing failure must not change incoming selection");
    check(p.snapshot()["presentationFailure"]["occurrence"]==outgoing,"Outgoing failure must remain observable under its own identity");
    check(p.snapshot()["recovery"]["pending"]==false&&p.snapshot()["recovery"]["attempt"]==0,"Outgoing failure must not charge incoming recovery budget");
    revision=p.revision();p.failed(outgoing,"Duplicate");check(p.revision()==revision,"Retired outgoing callback must be ignored");
    p.committed(incoming);p.presented(incoming);
    check(p.snapshot()["presentationFailure"].is_null(),"New presentation must clear outgoing failure");
    // The device-wide permission is the only source of an autoplay hold.
    auto held=playlist();held["items"][0]["id"]="held-work";
    p.command("artworkPermissions.set",{{"autoplay",false}});
    p.command("playback.replace",{{"playlist",held}});check(p.media_paused(),"Fixture must begin on autoplay hold");
    p.command("playback.pause",{{"paused",false}});check(!p.media_paused(),"Resume must release autoplay hold");
    p.failed(p.desired()->id,"Temporary decoder failure");p.tick(now+201000,now+201000);
    check(!p.media_paused(),"Automatic recovery must preserve explicit resume of autoplay-disabled media");
    p.command("artworkPermissions.set",{{"autoplay",true}});
    p.command("playback.sleep",{{"sleeping",true}});expect_no_artwork();
    p.command("playback.sleep",{{"sleeping",false}});p.command("playback.stop",ff::Json::object());expect_no_artwork();
    auto mixed=playlist();mixed["items"].push_back({{"source","https://example.org/healthy"},{"duration",0}});
    p.command("playback.replace",{{"playlist",mixed}});
    int64_t clock=now+201000;
    for(int item=0;item<2;++item){
      check(p.desired()->index==item,"An exhausted work must yield to a later work");
      for(int attempt=0;attempt<=3;++attempt){
        p.failed(p.desired()->id,"Broken source");
        clock+=8000;p.tick(clock,clock);
      }
    }
    auto last=p.desired()->id;p.tick(clock+60000,clock+60000);
    check(p.desired()->id==last && p.snapshot()["recovery"]["exhausted"]==true,"An all-broken list must stop");
    auto added=mixed["items"];added.push_back({{"source","https://example.org/added"},{"duration",0}});
    p.command("playback.update",{{"items",added}});p.tick(clock+61000,clock+61000);
    check(p.desired()->index==2,"Refreshed list must release exhausted selection");
    clock+=61000;
    for(int attempt=0;attempt<=3;++attempt){
      p.failed(p.desired()->id,"Unavailable");clock+=8000;
      if(attempt<3)p.tick(clock,clock);
    }
    p.command("playback.update",{{"items",ff::Json::array({{{"source","https://example.org/new"}}})}});
    p.tick(clock,clock);
    check(p.desired()->item["source"]=="https://example.org/new","Refresh can replace an exhausted occurrence");
    p.committed(p.desired()->id);p.presented(p.desired()->id);
    p.command("connectivity.set",{{"online",false}});
    p.command("overlay.set",{{"owner","setup"},{"state","connecting"}});
    p.command("playback.replace",{{"playlist",mixed}});
    check(p.overlay().is_null(),"An existing presentation must let the offline advisory yield");
    for(int attempt=0;attempt<=3;++attempt){
      p.failed(p.desired()->id,"Offline cache miss");clock+=8000;p.tick(clock,clock);
    }
    check(p.desired()->index==1,"A yielded advisory must allow failed offline artwork to advance");
    check_memory_limit(directory);
    check_offline_slot_timing(directory);
    check_delayed_network_policy(directory);
    std::filesystem::remove_all(directory);std::cout<<"Bounded renderer recovery checks passed\n";
  }catch(const std::exception& error){std::filesystem::remove_all(directory);std::cerr<<error.what()<<'\n';return 1;}
}
