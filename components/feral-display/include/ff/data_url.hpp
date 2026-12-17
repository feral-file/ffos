#pragma once
#include <optional>
#include <string>

namespace ff {
// The document a `data:` URL carries, read as Chromium reads it, which is the
// Fetch standard's "data: URL processor" with a few differences. A `?` is
// part of the document and the first `#` ends it. Null when a browser would
// report a network error: no comma, or a base64 body that is not base64.
struct DataUrl {
  std::string mime;  // The type and its charset only; a valid Content-Type.
  std::string body;
};
std::optional<DataUrl> parse_data_url(const std::string& source);
// Where the browser opens a `data:` source served at `origin`: with its
// fragment, which the work may read. HTML written with a raw `#` ends there in
// any browser, and the rest of the file is then a fragment; one that could
// pass Chromium's 2 MiB URL limit, at three bytes for an escaped character,
// is dropped, because the document would not open at all.
std::string work_url(const std::string& origin, const std::string& source);
// A page's URL as the player status reports it. A fragment can be megabytes,
// and the status is sent on every poll.
std::string reported_url(const std::string& url);
}  // namespace ff
