#pragma once
#include <mpv/client.h>
#include <iostream>
#include <optional>
#include <string>
#include <utility>
#include "ff/json.hpp"
#include "ff/media_kind.hpp"
namespace ff {
// Only verbose lines name the media type of a reply (web_page_reply).
inline constexpr char media_log_level[] = "v";
// What the one load of a media worker came to: `loaded`, or `error` with the
// source's fault when it is the source's. libmpv hands out queued events before
// log messages, so END_FILE can arrive ahead of the lines that explain it. A
// failure is therefore held until the queue is empty.
class MediaLoad {
 public:
  // Takes every event, MPV_EVENT_NONE included. Returns what to tell the host.
  std::optional<Json> take(mpv_handle* player, const mpv_event& event) {
    switch (event.event_id) {
      case MPV_EVENT_LOG_MESSAGE:
        read(*static_cast<mpv_event_log_message*>(event.data));
        break;
      case MPV_EVENT_PLAYBACK_RESTART:
        if (decoded_) return Json{{"event", "loaded"}};
        // libmpv also starts a file it could decode nothing of, such as a web
        // page under an image's name. Replies come in the order asked.
        for (const auto* name : {"video-params/w", "audio-params/samplerate"})
          require(mpv_get_property_async(player, 0, name, MPV_FORMAT_INT64) >= 0, "media_backend", name);
        break;
      case MPV_EVENT_GET_PROPERTY_REPLY: {
        if (event.reply_userdata != 0) break;  // Not asked here.
        const bool first = event.error >= 0 && !decoded_;
        decoded_ = decoded_ || first;
        if (first) return Json{{"event", "loaded"}};
        if (!decoded_ && static_cast<mpv_event_property*>(event.data)->name == std::string("audio-params/samplerate"))
          fail("no picture or sound was decoded");
        break;
      }
      case MPV_EVENT_END_FILE: {
        const auto& end = *static_cast<mpv_event_end_file*>(event.data);
        if (end.reason == MPV_END_FILE_REASON_ERROR) fail(mpv_error_string(end.error), end.error);
        break;
      }
      case MPV_EVENT_NONE:
        if (failure_) return report(*std::exchange(failure_, std::nullopt));
        break;
      default:
        break;
    }
    return std::nullopt;
  }

 private:
  struct Failure { std::string message; int error; };
  void fail(std::string message, int error = 0) {
    if (!failure_) failure_ = Failure{std::move(message), error};
  }
  Json report(const Failure& failure) const {
    Json event = {{"event", "error"}, {"message", failure.message + (last_error_.empty() ? "" : ": " + last_error_)}};
    // Only these two are the source's doing. A decoder that does not start can
    // be this device's memory or hardware, a load that got no refusal can be
    // its network, and so can bytes that stopped before the format was
    // recognized. A web page in place of the media may be a captive portal's.
    if (failure.error == MPV_ERROR_UNKNOWN_FORMAT && !transfer_trouble_ && !web_page_) event["stage"] = "decode";
    if (failure.error == MPV_ERROR_LOADING_FAILED && !refused_status_.empty()) {
      event["stage"] = "detect";
      event["code"] = refused_status_;
    }
    return event;
  }
  void read(const mpv_event_log_message& log) {
    web_page_ = web_page_ || web_page_reply(log.text);
    if (log.log_level > MPV_LOG_LEVEL_WARN) return;
    std::string text = log.text;
    for (size_t at = text.find("http"); at != std::string::npos; at = text.find("http", at + 4)) {
      const auto query = text.find('?', at), end = text.find_first_of(" \t\r\n", at);
      if (query != std::string::npos && (end == std::string::npos || query < end))
        text.replace(query, (end == std::string::npos ? text.size() : end) - query, "?<redacted>");
    }
    if (std::string(log.level) == "error") last_error_ = text.substr(0, 384);
    if (auto status = refused_status(text); !status.empty()) refused_status_ = status;
    if (std::string(log.prefix) == "curl") transfer_trouble_ = true;
    std::cerr << "media " << log.prefix << ": " << text.substr(0, 512);
  }
  bool decoded_ = false, transfer_trouble_ = false, web_page_ = false;
  std::string last_error_, refused_status_;
  std::optional<Failure> failure_;
};
}  // namespace ff
