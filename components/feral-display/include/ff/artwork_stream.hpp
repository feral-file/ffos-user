#pragma once
#include <cstdint>
#include <optional>
#include <stop_token>
#include <string>

// A work controld is still reading, offered over its stream socket
// (controld offlinecache.ServeStreams).
//
// What must stay true: the descriptor is bound to one source by the line sent
// here, before any artwork code exists. After it the only requests controld
// answers are "offset, length" about that one file, so the descriptor can be
// handed to the sandboxed media worker, which has no network and cannot reach
// the socket's path.
namespace ff {
struct ArtworkStream {
  int fd = -1;  // the caller closes it
  int64_t size = 0;
  std::string content_type;
};
// Only an ipfs work named by its device-local virtual host has a stream.
bool streamable_source(const std::string& source);
// Nothing when controld is not there or has no readable prefix of source.
// Bounded: controld is local, and this is called on the frame loop.
std::optional<ArtworkStream> open_artwork_stream(const std::string& socket_path, const std::string& source);
// A link that names a file by CID on some host; controld decides whether it reads it.
bool ipfs_link(const std::string& url);
// Asks controld to store the file url names and returns its device-local
// source, or nothing to let the request go where it was going. Blocks until
// controld has read it, so it is not for the frame loop.
std::optional<std::string> fetch_artwork_file(const std::string& socket_path, const std::string& url,
                                              std::stop_token stop);
}
