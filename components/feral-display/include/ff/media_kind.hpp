#pragma once
#include "ff/json.hpp"
namespace ff {
inline constexpr char local_artworks[] = "/home/feralfile/artworks/";
std::string local_artwork_name(const std::string& source);
 bool virtual_cache_source(const std::string& source);
bool native_raster(const Json& item); bool native_media(const Json& item);
// Whether an HTTP status is the source's own refusal of the work. Server errors
// are routinely transient, and the artwork proxy answers 502 when this device
// cannot connect. 405, 408 and 416 are about the request, not the work, and
// 429 is a temporary limit.
bool source_refused(int status);
// The refusal in a libmpv "HTTP error NNN" log line, or "".
std::string refused_status(std::string_view log);
// Whether a libmpv log line says the reply is a web page: for a media source,
// a captive portal or a gateway's error page.
bool web_page_reply(std::string_view log);
}
