#include "ff/data_url.hpp"
#include <algorithm>
#include <array>
#include <cstdint>
#include <string_view>

namespace ff {
namespace {
int hex(unsigned char c) {
  if (c >= '0' && c <= '9') return c - '0';
  c |= 0x20;
  return c >= 'a' && c <= 'f' ? c - 'a' + 10 : -1;
}
void trim(std::string& text) {
  const auto last = text.find_last_not_of(' ');
  text.erase(last == std::string::npos ? 0 : last + 1);
  text.erase(0, std::min(text.find_first_not_of(' '), text.size()));
}
// Removes a trailing `; base64` in any case, with the spaces a browser allows.
bool take_base64(std::string& mime) {
  constexpr std::string_view token = "base64";
  if (mime.size() < token.size()) return false;
  const auto at = mime.size() - token.size();
  for (size_t i = 0; i < token.size(); ++i)
    if ((i < 4 ? mime[at + i] | 0x20 : mime[at + i]) != token[i]) return false;
  const auto separator = mime.find_last_not_of(' ', at ? at - 1 : 0);
  if (!at || separator == std::string::npos || mime[separator] != ';') return false;
  mime.erase(separator);
  return true;
}
// A parameter that could not be sent in a header is ignored, as a browser
// ignores one it cannot read; the type and the other parameters stand.
// Built in one pass: the type part can be megabytes of separators.
void drop_unsendable_parameters(std::string& mime) {
  auto end = std::min(mime.find(';'), mime.size());
  auto kept = mime.substr(0, end);
  while (end < mime.size()) {
    const auto at = end;
    end = std::min(mime.find(';', at + 1), mime.size());
    if (std::all_of(mime.begin() + at, mime.begin() + end, [](unsigned char c) { return c >= 0x20 && c < 0x7f; }))
      kept.append(mime, at, end - at);
  }
  mime = std::move(kept);
}
// Anything that is not `type/subtype` is read as US-ASCII text.
bool valid_mime(const std::string& mime) {
  auto essence = mime.substr(0, mime.find(';'));
  trim(essence);
  const auto slash = essence.find('/');
  const auto token = [](unsigned char c) {
    return (c >= '0' && c <= '9') || ((c | 0x20) >= 'a' && (c | 0x20) <= 'z') ||
           std::string_view("!#$%&'*+-.^_`|~").find(char(c)) != std::string_view::npos;
  };
  return slash != std::string::npos && slash && slash + 1 < essence.size() &&
         std::all_of(essence.begin(), essence.begin() + slash, token) &&
         std::all_of(essence.begin() + slash + 1, essence.end(), token);
}
// Forgiving base64: ASCII whitespace is ignored and padding is optional.
bool decode_base64(std::string& text) {
  static constexpr auto table = [] {
    std::array<int8_t, 256> values{};
    values.fill(-1);
    constexpr std::string_view alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    for (size_t i = 0; i < alphabet.size(); ++i) values[static_cast<unsigned char>(alphabet[i])] = int8_t(i);
    return values;
  }();
  std::erase_if(text, [](char c) { return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'; });
  if (text.size() % 4 == 0)
    for (int i = 0; i < 2 && text.ends_with('='); ++i) text.pop_back();
  if (text.size() % 4 == 1) return false;
  size_t out = 0;
  uint32_t bits = 0;
  int held = 0;
  for (const unsigned char c : text) {
    if (table[c] < 0) return false;
    bits = bits << 6 | uint32_t(table[c]);
    if ((held += 6) >= 8) text[out++] = char(bits >> (held -= 8));
  }
  text.resize(out);
  return true;
}
}  // namespace

std::optional<DataUrl> parse_data_url(const std::string& source) {
  // The URL parser drops trailing spaces, the fragment, and tabs and line
  // breaks anywhere.
  size_t end = source.size();
  while (end && static_cast<unsigned char>(source[end - 1]) <= ' ') --end;
  auto url = source.substr(0, std::min(end, source.find('#')));
  std::erase_if(url, [](char c) { return c == '\t' || c == '\n' || c == '\r'; });
  const auto comma = url.find(',');
  if (!url.starts_with("data:") || comma == std::string::npos) return std::nullopt;
  DataUrl result{url.substr(5, comma - 5), {}};
  // An escape that is not two hex digits stays as written.
  auto& body = result.body;
  body.reserve(url.size() - comma);
  for (size_t i = comma + 1; i < url.size(); ++i) {
    if (url[i] == '%' && i + 2 < url.size() && hex(url[i + 1]) >= 0 && hex(url[i + 2]) >= 0) {
      body.push_back(char(hex(url[i + 1]) << 4 | hex(url[i + 2])));
      i += 2;
    } else {
      body.push_back(url[i]);
    }
  }
  trim(result.mime);
  if (take_base64(result.mime)) {
    if (!decode_base64(body)) return std::nullopt;
    trim(result.mime);
  }
  if (result.mime.starts_with(';')) result.mime.insert(0, "text/plain");
  drop_unsendable_parameters(result.mime);
  if (!valid_mime(result.mime)) result.mime = "text/plain;charset=US-ASCII";
  return result;
}
std::string work_url(const std::string& origin, const std::string& source) {
  const auto fragment = source.find('#');
  if (fragment == std::string::npos || source.size() - fragment > 512 * 1024) return origin;
  return origin + source.substr(fragment);
}
std::string reported_url(std::string url) {
  if (url.size() > 2048) url.resize(2048);
  return url;
}
}  // namespace ff
