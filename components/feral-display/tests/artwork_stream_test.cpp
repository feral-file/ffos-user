#include "ff/artwork_stream.hpp"

#include <sys/socket.h>
#include <sys/un.h>
#include <unistd.h>

#include <cstdlib>
#include <cstring>
#include <iostream>
#include <string>
#include <thread>

namespace {
void check(bool condition, const char* what) {
  if (!condition) {
    std::cerr << "FAIL: " << what << '\n';
    std::exit(1);
  }
}
// Answers one connection with reply, and records the hello it read.
struct Server {
  std::string path;
  int listener;
  std::string hello;
  std::thread worker;
  Server(const std::string& directory, const std::string& reply) : path(directory + "/s.sock") {
    unlink(path.c_str());
    sockaddr_un address{};
    address.sun_family = AF_UNIX;
    std::memcpy(address.sun_path, path.c_str(), path.size() + 1);
    listener = socket(AF_UNIX, SOCK_STREAM, 0);
    check(listener >= 0 && !bind(listener, reinterpret_cast<sockaddr*>(&address), sizeof(address)) &&
              !listen(listener, 1), "listen");
    worker = std::thread([this, reply] {
      int client = accept(listener, nullptr, nullptr);
      if (client < 0) return;
      for (char c = 0; read(client, &c, 1) == 1 && c != '\n';) hello += c;
      // Keep the connection until the client is done with it.
      if (!reply.empty()) {
        (void)!write(client, reply.data(), reply.size());
        char end = 0;
        while (reply.starts_with("ok ") && read(client, &end, 1) == 1) {}
      } else sleep(1);
      close(client);
    });
  }
  ~Server() {
    worker.join();
    close(listener);
    unlink(path.c_str());
  }
};
}

int main() {
  const std::string source = "https://bafy.ipfs.invalid/";
  check(ff::streamable_source(source), "ipfs virtual host");
  for (const char* other : {"https://ipfs.io/ipfs/bafy", "https://bafy.ipfs.invalid.example/", "http://bafy.ipfs.invalid/",
                            "https://example.com/bafy.ipfs.invalid/", "ipfs://bafy", "file:///x.ipfs.invalid"})
    check(!ff::streamable_source(other), other);
  char directory[] = "/tmp/ffsXXXXXX";
  check(mkdtemp(directory), "temporary directory");
  check(ff::ipfs_link("https://ipfs.io/ipfs/bafy/a.png"), "gateway path");
  check(ff::ipfs_link("https://bafy.ipfs.dweb.link/a.png"), "gateway subdomain");
  for (const char* other : {"https://bafy.ipfs.invalid/a", "https://example.com/a.js",
                            "https://example.com/x?u=/ipfs/bafy", "data:text/plain,/ipfs/"})
    check(!ff::ipfs_link(other), other);
  {
    Server server(directory, "ok https://bafy.ipfs.invalid/a.png\n");
    auto fetched = ff::fetch_artwork_file(server.path, "https://ipfs.io/ipfs/bafy/a.png", {});
    check(fetched && *fetched == "https://bafy.ipfs.invalid/a.png", "fetched");
  }
  {
    Server server(directory, "no\n");
    check(!ff::fetch_artwork_file(server.path, "https://ipfs.io/ipfs/bafy/a.png", {}), "refused");
  }
  {
    Server server(directory, "ok 1234 video/mp4\n");
    auto stream = ff::open_artwork_stream(server.path, source);
    check(stream && stream->size == 1234 && stream->content_type == "video/mp4" && stream->fd >= 0, "offered");
    close(stream->fd);
    server.worker.join();
    check(server.hello == "ff-stream 1 " + source, "hello names the source");
    server.worker = std::thread([] {});
  }
  for (const char* reply : {"no\n", "ok\n", "ok x video/mp4\n", "ok -1 video/mp4\n", "HTTP/1.1 200\n", ""}) {
    Server server(directory, reply);
    check(!ff::open_artwork_stream(server.path, source), "refused answer");
  }
  check(!ff::open_artwork_stream(std::string(directory) + "/none", source), "no server");
  check(!ff::open_artwork_stream(std::string(directory) + "/s.sock", source + "\nff-stream 1 other"), "one line only");
  rmdir(directory);
  return 0;
}
