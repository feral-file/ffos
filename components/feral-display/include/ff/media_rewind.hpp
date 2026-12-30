#pragma once
#include <mpv/client.h>
#include <string>
#include <utility>
#include "ff/json.hpp"
namespace ff {
// Starts a source again from its first frame, also one whose server does not
// answer Range requests (arweave.net, feral-file/ffos#336).
//
// libmpv can rewind such a source only while its demuxer still holds the
// start. Past that the seek goes nowhere and still reports success, and
// `loop-file` repeats it without a pause: the last frame stays up for good.
// So the start is asked for first, and a source that has lost it is loaded
// again by the same player, which already knows it is media.
//
// A play that ended without showing anything is an error, not a loop: an MP4
// with its index at the end, or a reply cut short, would download again at
// once and forever.
class MediaRewind {
 public:
  void source(std::string source) { source_ = std::move(source); }
  // False only once libmpv has said so: most sources can seek.
  bool seekable() const { return seekable_; }
  // The old file is gone and the new one has no frame yet. Drawing now would
  // replace the held last frame with an empty one. libmpv still has to be
  // rendered (without drawing), or its video output waits for each frame.
  bool reloading() const { return state_ == State::reloading || state_ == State::started; }
  void start(mpv_handle* player) {
    if (state_ != State::idle) return;
    if (seekable_) return seek(player);
    // Asynchronous: a synchronous call can wait for the render thread.
    // Replies come in the order asked.
    for (const auto* name : {position, cache_state})
      require(mpv_get_property_async(player, reply_tag, name, MPV_FORMAT_NODE) >= 0, "media_backend", name);
    state_ = State::asked;
  }
  // Takes every event.
  void take(mpv_handle* player, const mpv_event& event) {
    if (event.event_id == MPV_EVENT_PROPERTY_CHANGE) {
      const auto& property = *static_cast<mpv_event_property*>(event.data);
      if (property.format != MPV_FORMAT_NODE) return;
      const auto& node = *static_cast<mpv_node*>(property.data);
      if (node.format != MPV_FORMAT_FLAG) return;
      if (property.name == std::string_view("seekable")) seekable_ = node.u.flag;
      if (property.name == std::string_view("eof-reached")) ended_ = node.u.flag;
    } else if (event.event_id == MPV_EVENT_GET_PROPERTY_REPLY && event.reply_userdata == reply_tag && state_ == State::asked) {
      const auto& property = *static_cast<mpv_event_property*>(event.data);
      if (property.name == std::string_view(position)) {
        const bool played = event.error >= 0 && moved(*static_cast<mpv_node*>(property.data));
        require(played || !ended_, "media_source", "The media ended without playing");
        return;
      }
      state_ = State::idle;
      if (event.error >= 0 && holds_start(*static_cast<mpv_node*>(property.data))) return seek(player);
      const char* words[] = {"loadfile", source_.c_str(), "replace", nullptr};
      require(mpv_command_async(player, 0, words) >= 0, "media_backend", "reload media");
      state_ = State::reloading;
    } else if (event.event_id == MPV_EVENT_START_FILE && state_ == State::reloading) {
      state_ = State::started;
    } else if (event.event_id == MPV_EVENT_PLAYBACK_RESTART && state_ == State::started) {
      // A restart before START_FILE belongs to an earlier seek.
      state_ = State::idle;
    }
  }

  // Marks the replies that are this class's own.
  static constexpr uint64_t reply_tag = 336;

 private:
  enum class State { idle, asked, reloading, started };
  static constexpr char position[] = "time-pos", cache_state[] = "demuxer-cache-state";
  static bool moved(const mpv_node& time) { return time.format == MPV_FORMAT_DOUBLE && time.u.double_ > 0; }
  static bool holds_start(const mpv_node& state) {
    if (state.format != MPV_FORMAT_NODE_MAP) return false;
    for (int i = 0; i < state.u.list->num; ++i)
      if (state.u.list->keys[i] == std::string_view("bof-cached") && state.u.list->values[i].format == MPV_FORMAT_FLAG)
        return state.u.list->values[i].u.flag;
    return false;
  }
  static void seek(mpv_handle* player) {
    const char* words[] = {"seek", "0", "absolute+exact", nullptr};
    require(mpv_command_async(player, 0, words) >= 0, "media_backend", "rewind media");
  }
  std::string source_;
  bool seekable_ = true, ended_ = false;
  State state_ = State::idle;
};
}  // namespace ff
