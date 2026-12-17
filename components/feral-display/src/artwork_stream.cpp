#include "ff/artwork_stream.hpp"

#include <fcntl.h>
#include <poll.h>
#include <sys/socket.h>
#include <sys/time.h>
#include <sys/un.h>
#include <unistd.h>

#include <algorithm>
#include <cctype>
#include <cerrno>
#include <cstring>

namespace ff {
bool streamable_source(const std::string& source) {
  if (!source.starts_with("https://")) return false;
  auto host = source.substr(8, source.find_first_of("/:?#", 8) - 8);
  std::transform(host.begin(), host.end(), host.begin(), [](unsigned char c) { return std::tolower(c); });
  return host.ends_with(".ipfs.invalid");
}

std::optional<ArtworkStream> open_artwork_stream(const std::string& socket_path, const std::string& source) {
  sockaddr_un address{};
  address.sun_family = AF_UNIX;
  if (socket_path.size() >= sizeof(address.sun_path) || source.find('\n') != source.npos ||
      source.size() > 8192)
    return std::nullopt;
  std::memcpy(address.sun_path, socket_path.c_str(), socket_path.size() + 1);
  int fd = socket(AF_UNIX, SOCK_STREAM, 0);
  if (fd < 0) return std::nullopt;
  auto refuse = [&]() -> std::optional<ArtworkStream> {
    close(fd);
    return std::nullopt;
  };
  timeval bound{0, 200000};
  if (fcntl(fd, F_SETFD, FD_CLOEXEC) || setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &bound, sizeof(bound)) ||
      setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &bound, sizeof(bound)) ||
      connect(fd, reinterpret_cast<const sockaddr*>(&address), sizeof(address)))
    return refuse();
  const std::string hello = "ff-stream 1 " + source + "\n";
  for (size_t sent = 0; sent < hello.size();) {
    auto n = send(fd, hello.data() + sent, hello.size() - sent, MSG_NOSIGNAL);
    if (n <= 0) return refuse();
    sent += n;
  }
  std::string line;
  for (char c = 0;;) {
    if (recv(fd, &c, 1, 0) != 1 || line.size() > 256) return refuse();
    if (c == '\n') break;
    line += c;
  }
  const auto space = line.find(' ', 3);
  if (!line.starts_with("ok ") || space == line.npos) return refuse();
  const auto digits = line.substr(3, space - 3);
  if (digits.empty() || digits.size() > 12 || digits.find_first_not_of("0123456789") != digits.npos)
    return refuse();
  // The worker waits as long as controld takes to read the next part.
  bound = {};
  if (setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &bound, sizeof(bound))) return refuse();
  return ArtworkStream{fd, std::stoll(digits), line.substr(space + 1)};
}

bool ipfs_link(const std::string& url) {
  const auto scheme = url.starts_with("https://") ? 8 : url.starts_with("http://") ? 7 : 0;
  if (!scheme) return false;
  const auto end = std::min(url.find_first_of("/?#", scheme), url.size());
  const auto host = url.substr(scheme, end - scheme);
  if (host.find(".invalid") != host.npos) return false;
  const auto path = url.substr(end, url.find_first_of("?#", end) - end);
  return host.find(".ipfs.") != host.npos || path.starts_with("/ipfs/");
}

std::optional<std::string> fetch_artwork_file(const std::string& socket_path, const std::string& url,
                                              std::stop_token stop) {
  sockaddr_un address{};
  address.sun_family = AF_UNIX;
  if (socket_path.size() >= sizeof(address.sun_path) || url.find('\n') != url.npos || url.size() > 8192)
    return std::nullopt;
  std::memcpy(address.sun_path, socket_path.c_str(), socket_path.size() + 1);
  int fd = socket(AF_UNIX, SOCK_STREAM, 0);
  if (fd < 0) return std::nullopt;
  std::string line;
  const std::string hello = "ff-fetch 1 " + url + "\n";
  if (!fcntl(fd, F_SETFD, FD_CLOEXEC) &&
      !connect(fd, reinterpret_cast<const sockaddr*>(&address), sizeof(address)) &&
      send(fd, hello.data(), hello.size(), MSG_NOSIGNAL) == static_cast<ssize_t>(hello.size())) {
    pollfd ready{fd, POLLIN, 0};
    while (!stop.stop_requested() && line.size() <= 16384) {
      const int n = poll(&ready, 1, 200);
      if (n < 0 && errno != EINTR) break;
      if (n <= 0) continue;
      char c = 0;
      if (recv(fd, &c, 1, 0) != 1 || c == '\n') break;
      line += c;
    }
  }
  close(fd);
  if (!line.starts_with("ok https://")) return std::nullopt;
  return line.substr(3);
}
}
