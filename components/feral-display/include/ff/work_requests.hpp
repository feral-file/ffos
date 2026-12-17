#pragma once
#include <deque>
#include <optional>
#include <string>
#include <utility>

#include "ff/json.hpp"

namespace ff {
// Requests a work carried in a data: URL makes to its own origin, waiting for
// an answer. One answer decodes and encodes the whole work, up to 16 MiB, on
// the frame loop, and a page can ask hundreds of times at once, so the host
// takes one per pass, and none while its pipe still holds the last.
class WorkRequests {
 public:
  struct Request {
    std::string session, id;
    bool document;  // The work itself; anything else there does not exist.
  };
  // The main frame opening the work again ends the page that made the earlier
  // requests, an unanswered navigation included.
  void add(Request request, bool main_frame_navigation) {
    if (main_frame_navigation) waiting_.clear();
    // Requests the page aborts still wait here, so an abort loop would grow
    // this without end.
    require(waiting_.size() < 256, "browser_backpressure", "The work asks for itself faster than it can be answered");
    waiting_.push_back(std::move(request));
  }
  std::optional<Request> next(size_t queued_output_bytes) {
    if (waiting_.empty() || queued_output_bytes >= 1024 * 1024) return std::nullopt;
    auto request = std::move(waiting_.front());
    waiting_.pop_front();
    return request;
  }

 private:
  std::deque<Request> waiting_;
};
}  // namespace ff
