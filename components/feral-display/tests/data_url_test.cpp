#include "ff/data_url.hpp"

#include <iostream>

#include "ff/json.hpp"

// Expected values follow the Fetch standard's "data: URL processor", checked
// against what Chromium loads (feral-file/feral-file#3587).
int main() {
  try {
    const auto expect = [](const std::string& source, const std::string& mime, const std::string& body) {
      const auto parsed = ff::parse_data_url(source);
      ff::require(parsed && parsed->mime == mime && parsed->body == body, "test",
                  source.substr(0, 80) + " read as " + (parsed ? parsed->mime + " | " + parsed->body.substr(0, 80) : "invalid"));
    };
    expect("data:text/html,<p>hi</p>", "text/html", "<p>hi</p>");
    expect("data:text/html;charset=utf-8,caf%C3%A9 caf\xc3\xa9", "text/html;charset=utf-8", "caf\xc3\xa9 caf\xc3\xa9");
    expect("data:text/html;charset=utf-8;base64,PHA+aGk8L3A+", "text/html;charset=utf-8", "<p>hi</p>");
    expect("data:text/html ; BASE64 ,PHA+", "text/html", "<p>");
    expect("data:text/html;base64,PHA%2BaGk8L3A%2B", "text/html", "<p>hi</p>");
    expect("data:text/html;base64, aG\nk ", "text/html", "hi");
    expect("data:text/html;base64,aGk", "text/html", "hi");
    expect("data:text/html;base64,", "text/html", "");
    expect("data:image/png;base64,AAEC/w==", "image/png", std::string("\0\1\2\xff", 4));
    // Without a usable media type the document is plain text.
    expect("data:,Hello", "text/plain;charset=US-ASCII", "Hello");
    expect("data:;charset=utf-8,x", "text/plain;charset=utf-8", "x");
    expect("data:;base64,aGk=", "text/plain;charset=US-ASCII", "hi");
    expect("data:nonsense,x", "text/plain;charset=US-ASCII", "x");
    expect("data:text/html;a=\xc3\xa9,x", "text/plain;charset=US-ASCII", "x");
    // `base64` counts only as the last parameter.
    expect("data:text/html;base64;charset=utf-8,aGk=", "text/html;base64;charset=utf-8", "aGk=");
    // A `#` ends the document, a `?` and a later comma do not.
    expect("data:text/html,<a href='?a,b'>#top", "text/html", "<a href='?a,b'>");
    expect("data:text/html,a%23b#c", "text/html", "a#b");
    // The URL parser drops tabs and line breaks; escaped ones are content.
    expect("data:text/html,a\r\n\tb%0Ac  ", "text/html", "ab\nc");
    // An escape that is not one stays as written.
    expect("data:text/html,100% %zz %4", "text/html", "100% %zz %4");
    expect("data:text/html;base64,PHA+#frag", "text/html", "<p>");
    for (const auto& source : {"data:text/html", "data:text/html;base64,A", "data:text/html;base64,a=k=", "data:text/html;base64,aG*k",
                               "data:text/html#,x", "https://example.org/,x", ""})
      ff::require(!ff::parse_data_url(source), "test", std::string("Must be refused: ") + source);
    std::cout << "data: URL media type, base64, escape, fragment and refusal checks passed\n";
  } catch (const std::exception& e) {
    std::cerr << e.what() << '\n';
    return 1;
  }
}
