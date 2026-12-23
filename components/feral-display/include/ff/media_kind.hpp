#pragma once
#include "ff/json.hpp"
namespace ff {
inline constexpr char local_artworks[] = "/home/feralfile/artworks/";
std::string local_artwork_name(const std::string& source);
 // A source controld reads itself and keeps in the offline store: its host is
 // under .invalid, so a file the store does not hold must fail, never go out.
 bool virtual_cache_source(const std::string& source);
 // The virtual sources that run with no network at all. An onchfs work is
 // whole by construction; a web3 or IPFS page may still load a library.
 bool isolated_source(const std::string& source);
 // A work read by its IPFS address (controld contentpath/ipfs.go).
 bool addressed_source(const std::string& source);
 // The item as it is loaded: from the device's own copy when controld named
 // one in ffLocalSource. Everything else (identity, status, history, the app)
 // keeps the item's own source.
 Json loaded_item(const Json& item);
// Whether this player can load the item's source. The same list as
// contentpath.SourcePlayability in feral-controld, which reports the item;
// anything else is skipped and never mounted.
bool loadable_source(const Json& item);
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
