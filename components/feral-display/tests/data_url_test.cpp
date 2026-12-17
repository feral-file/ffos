#include "ff/data_url.hpp"

#include <chrono>
#include <iostream>

#include "ff/json.hpp"
#include "ff/work_requests.hpp"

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
    // Only the charset is kept, and it is the one Chromium takes from a data:
    // URL: the first with a value, whatever quotes surround it.
    expect("data:text/html;name=\xc3\xa9;charset=utf-8,x", "text/html;charset=utf-8", "x");
    expect("data:text/html;charset=utf-8;name=\xc3\xa9;base64,aGk=", "text/html;charset=utf-8", "hi");
    expect("data:text/html;name=\"a;\xc3\xa9\";charset=utf-8,x", "text/html;charset=utf-8", "x");
    expect("data:text/html;name=\"a;\xc3\xa9;charset=utf-8,x", "text/html;charset=utf-8", "x");
    expect("data:text/html; CharSet=big5 ;charset=utf-8,x", "text/html;charset=big5", "x");
    expect("data:text/html;charset=;charset=utf-8,x", "text/html;charset=utf-8", "x");
    expect("data:text/html;charset=\xc3\xa9;charset=utf-8,x", "text/html", "x");
    expect("data:text/html;xcharset=utf-8;charset,x", "text/html", "x");
    // A charset with a space in it names no encoding.
    for (const std::string charset : {" utf-8", "\" utf-8\"", "\tutf-8", "utf\n-8"})
      expect("data:text/html;charset=" + charset + ",x", "text/html", "x");
    // Only spaces may stand around a parameter.
    expect("data:text/html;  charset=utf-8 ,x", "text/html;charset=utf-8", "x");
    // One starting with a space is passed over; any other ends the search.
    expect("data:text/html;charset= utf-8;charset=big5,x", "text/html;charset=big5", "x");
    expect("data:text/html;charset=\" utf-8\";charset=big5,x", "text/html;charset=big5", "x");
    expect("data:text/html;charset=nonsense;charset=utf-8,x", "text/html;charset=nonsense", "x");
    expect("data:text/html;charset=\tutf-8;charset=big5,x", "text/html", "x");
    expect("data:text/html;\tcharset=utf-8,x", "text/html", "x");
    expect("data:text/h\xc3\xa9,x", "text/plain;charset=US-ASCII", "x");
    // `base64` counts only as the last parameter.
    expect("data:text/html;base64;charset=utf-8,aGk=", "text/html;charset=utf-8", "aGk=");
    // A `#` ends the document, a `?` and a later comma do not.
    expect("data:text/html,<a href='?a,b'>#top", "text/html", "<a href='?a,b'>");
    expect("data:text/html,a%23b#c", "text/html", "a#b");
    // Tabs and line breaks are content, escaped or not; only trailing ones go.
    expect("data:text/html,a\r\n\tb%0Ac \n ", "text/html", "a\r\n\tb\nc");
    expect("data:text/html,<script>\n// note\nrun()</script>", "text/html", "<script>\n// note\nrun()</script>");
    // An escape that is not one stays as written.
    expect("data:text/html,100% %zz %4", "text/html", "100% %zz %4");
    expect("data:text/html;base64,PHA+#frag", "text/html", "<p>");
    for (const auto& source : {"data:text/html", "data:text/html;base64,A", "data:text/html;base64,a=k=", "data:text/html;base64,aG*k",
                               "data:text/html#,x", "https://example.org/,x", ""})
      ff::require(!ff::parse_data_url(source), "test", std::string("Must be refused: ") + source);
    // The parser runs on the frame loop, on whatever was cast: its time must
    // grow with the source and no faster. These take milliseconds.
    for (const std::string unit : {";\x01", ";a", " ;", ";", "%3b", "\n;", ";charset=", "; charset"}) {
      std::string type;
      while (type.size() < 3000000) type += unit;
      const auto started = std::chrono::steady_clock::now();
      const auto parsed = ff::parse_data_url("data:text/html" + type + ";base64,aGk=");
      ff::require(parsed && parsed->body == "hi", "test", "A long media type must still parse");
      ff::require(std::chrono::steady_clock::now() - started < std::chrono::seconds(2), "test",
                  "Parsing a long media type must take linear time");
    }
    // HTML written with raw `#` colors: the work opens at its first part, and
    // neither the URL nor the status carries megabytes.
    const std::string origin = "http://a.localhost/";
    ff::require(ff::work_url(origin, "data:text/html,x#seed=1") == origin + "#seed=1", "test", "A work keeps its fragment");
    ff::require(ff::work_url(origin, "data:text/html,x") == origin, "test", "A work without a fragment opens at its origin");
    const auto colors = "data:text/html,<p>a</p><b style='color:#" + std::string(2500000, ' ');
    ff::require(ff::work_url(origin, colors) == origin, "test", "A fragment Chromium would refuse is dropped");
    expect(colors, "text/html", "<p>a</p><b style='color:");
    ff::require(ff::utf8_prefix("a\xc3\xa9", 3) == "a\xc3\xa9" && ff::utf8_prefix("a\xc3\xa9", 2) == "a" &&
                    ff::utf8_prefix("\xf0\x9f\x8e\xa8z", 3).empty() && ff::utf8_prefix("\xf0\x9f\x8e\xa8z", 4) == "\xf0\x9f\x8e\xa8",
                "test", "Text is cut between characters");
    ff::require(ff::reported_url(origin + "#seed=1") == origin + "#seed=1" &&
                    ff::reported_url(origin + "#" + std::string(400000, 'f')).size() == 2048,
                "test", "The status reports a bounded URL");
    // A page asking for itself hundreds of times costs one answer a pass.
    ff::WorkRequests requests;
    for (int i = 0; i < 200; ++i) requests.add({"page", std::to_string(i), true}, false);
    const auto first = requests.next(0);
    ff::require(first && first->id == "0" && !requests.next(16 * 1024 * 1024) && requests.next(0)->id == "1", "test",
                "Requests are answered in order, and none while the last answer is still being sent");
    requests.add({"page", "reload", true}, true);
    requests.add({"page", "missing", false}, false);
    ff::require(requests.next(0)->id == "reload" && !requests.next(0)->document && !requests.next(0), "test",
                "A navigation of the main frame drops what the page before it asked for");
    size_t waiting = 0;
    try {
      for (; waiting < 10000; ++waiting) requests.add({"page", "aborted", true}, false);
    } catch (const ff::Error&) {}
    ff::require(waiting == 256, "test", "A work that keeps asking for itself is stopped, not queued without end");
    std::cout << "data: URL media type, base64, escape, fragment and refusal checks passed\n";
  } catch (const std::exception& e) {
    std::cerr << e.what() << '\n';
    return 1;
  }
}
