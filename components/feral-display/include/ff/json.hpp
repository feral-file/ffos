#pragma once
#include <json.hpp>
#include <stdexcept>
#include <string>
#include <string_view>

namespace ff {
using Json = nlohmann::json;
// The largest playlist the player casts (feral-file/feral-file#3597, step 3).
// Chosen from the feed and a device probe: at 10,000 items, 16 MiB fits 99.3%
// of published playlists by average item size, and it is also where the URL
// fetch and the signature check in feral-controld stop. The player reports
// both in hello (`limits`); feral-controld advertises them to senders.
inline constexpr size_t max_playlist_items = 10000;
inline constexpr size_t max_playlist_bytes = 16 * 1024 * 1024;
// What a released player accepted. A document within these stays in the saved
// layout that player reads (store.hpp), and a version 1 connection, which
// receives whole documents in every snapshot, is held to them.
inline constexpr size_t released_playlist_items = 4096;
inline constexpr size_t released_playlist_bytes = 1024 * 1024;
// An artwork URL, and a whole item. A `data:` source carries the work itself,
// so only the document bounds it (feral-file/feral-file#3587); the rest of its
// item keeps the item bound. Released players refuse a source over this size.
inline constexpr size_t max_source_url_bytes = 16 * 1024;
inline constexpr size_t max_item_bytes = 64 * 1024;
// One message on the control socket: a playlist of max_playlist_bytes plus
// the request or reply around it. Reported in hello as maxFrameBytes.
inline constexpr size_t max_frame = 24 * 1024 * 1024;
// The saved state without its large documents, and the receipt window.
inline constexpr size_t max_state_bytes = 4 * 1024 * 1024;
struct Error : std::runtime_error {
  std::string code;
  Error(std::string code, std::string detail) : std::runtime_error(std::move(detail)), code(std::move(code)) {}
};
Json parse(std::string_view text);
std::string uuid();
int64_t wall_ms();
void require(bool condition, std::string_view code, std::string_view detail);
void fields(const Json& value, std::initializer_list<std::string_view> allowed);
std::string string_field(const Json& value, const char* name, size_t maximum = 4096);
// At most `limit` bytes of `text`, never ending inside a character: half of one
// is not UTF-8, and writing the JSON that holds it throws.
std::string utf8_prefix(const std::string& text, size_t limit);
}
