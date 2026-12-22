#include "ff/inline_media.hpp"

#include <fcntl.h>
#include <sys/mman.h>
#include <unistd.h>

#include "ff/data_url.hpp"
#include "ff/json.hpp"
namespace ff {
int inline_media_fd(const std::string& source) {
  const auto parsed = parse_data_url(source);
  require(parsed.has_value(), "media_source", "Invalid inline media URL");
  const auto& data = parsed->body;
  require(!data.empty(), "media_source", "Empty inline media");
  int fd = memfd_create("ff-inline-media", MFD_CLOEXEC | MFD_ALLOW_SEALING);
  require(fd >= 0, "media_source", "Cannot create inline media file");
  size_t offset = 0;
  while (offset < data.size()) {
    auto n = write(fd, data.data() + offset, data.size() - offset);
    if (n <= 0) {
      close(fd);
      throw Error("media_source", "Cannot write inline media");
    }
    offset += n;
  }
  if (lseek(fd, 0, SEEK_SET) < 0 ||
      fcntl(fd, F_ADD_SEALS, F_SEAL_WRITE | F_SEAL_GROW | F_SEAL_SHRINK | F_SEAL_SEAL) < 0) {
    close(fd);
    throw Error("media_source", "Cannot seal inline media");
  }
  return fd;
}
}  // namespace ff
