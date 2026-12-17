#pragma once
#include <optional>
#include <string>

namespace ff {
// The document a `data:` URL carries, read as a browser reads it: the URL
// parser's clean-up, then the Fetch standard's "data: URL processor". A `?` is
// part of the document and the first `#` ends it. Null when a browser would
// report a network error: no comma, or a base64 body that is not base64.
struct DataUrl {
  std::string mime;  // As declared, parameters included; a valid Content-Type.
  std::string body;
};
std::optional<DataUrl> parse_data_url(const std::string& source);
}  // namespace ff
