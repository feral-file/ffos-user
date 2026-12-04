#include "ff/server.hpp"
#include <algorithm>
#include <cerrno>
#include <chrono>
#include <cstring>
#include <filesystem>
#include <iostream>
#include <fcntl.h>
#include <sys/file.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/un.h>
#include <unistd.h>

namespace ff {
namespace {
// Bytes one connection may read, and separately write, in one pass of the
// frame loop. A reading speed, not a size limit: a frame of any allowed size
// arrives across as many passes as it needs. 4 MiB receives today's largest
// frame in one pass and a 16 MiB one in about four.
constexpr size_t io_budget = 4 * 1024 * 1024;
void nonblocking(int fd) {
  require(fcntl(fd, F_SETFL, fcntl(fd, F_GETFL) | O_NONBLOCK) != -1 && fcntl(fd, F_SETFD, FD_CLOEXEC) != -1, "socket_error", "Cannot set socket flags");
}
bool trusted(int fd) {
#ifdef __linux__
  struct ucred credentials {}; socklen_t size = sizeof credentials;
  return getsockopt(fd, SOL_SOCKET, SO_PEERCRED, &credentials, &size) == 0 && credentials.uid == geteuid();
#else
  uid_t uid; gid_t gid; return getpeereid(fd, &uid, &gid) == 0 && uid == geteuid();
#endif
}
}
Server::Server(const std::string& path, Protocol& protocol, std::function<int64_t()> clock, size_t admission_threshold)
    : path_(path), protocol_(protocol), clock_(std::move(clock)), admission_threshold_(admission_threshold) {
  if (!clock_) clock_ = [] { return std::chrono::duration_cast<std::chrono::milliseconds>(std::chrono::steady_clock::now().time_since_epoch()).count(); };
  sockaddr_un address {}; address.sun_family = AF_UNIX;
  require(path.size() < sizeof address.sun_path, "socket_error", "Socket path too long");
  auto directory = std::filesystem::path(path).parent_path();
  std::filesystem::create_directories(directory);
  struct stat st {};
  require(lstat(directory.c_str(), &st) == 0 && S_ISDIR(st.st_mode) && st.st_uid == geteuid() && (st.st_mode & 0077) == 0,
          "socket_permissions", "Socket parent must be an owned directory with mode 0700");
  try {
    lock_ = open((path + ".lock").c_str(), O_CREAT | O_RDWR | O_CLOEXEC | O_NOFOLLOW, 0600);
    require(lock_ >= 0 && flock(lock_, LOCK_EX | LOCK_NB) == 0, "already_running", "Runtime already owns the socket");
    if (lstat(path.c_str(), &st) == 0) {
      require(S_ISSOCK(st.st_mode) && st.st_uid == geteuid(), "socket_permissions", "Refusing to unlink a foreign path");
      require(unlink(path.c_str()) == 0, "socket_error", "Cannot remove stale socket");
    } else require(errno == ENOENT, "socket_error", "Cannot inspect socket path");
    listener_ = socket(AF_UNIX, SOCK_STREAM, 0);
    require(listener_ >= 0, "socket_error", "Cannot create socket"); nonblocking(listener_);
    std::memcpy(address.sun_path, path.c_str(), path.size() + 1);
    require(bind(listener_, reinterpret_cast<sockaddr*>(&address), sizeof address) == 0, "socket_error", "Cannot bind socket");
    require(chmod(path.c_str(), 0600) == 0 && listen(listener_, 8) == 0, "socket_error", "Cannot listen on private socket");
  } catch (...) { if (listener_ >= 0) close(listener_); if (lock_ >= 0) close(lock_); throw; }
  // Last: nothing above can throw once the thread exists.
  admitter_ = std::thread([this] { admit_loop(); });
  // Superseded documents are freed on that thread: the job owns them, and
  // running it destroys them.
  protocol_.set_document_disposer([this](std::vector<DocumentPtr> unshared) {
    enqueue([unshared = std::move(unshared)]() mutable { unshared.clear(); });
  });
}
void Server::enqueue(std::function<void()> job) {
  {
    std::lock_guard lock(admit_mutex_);
    admit_queue_.push_back(std::move(job));
  }
  admit_ready_.notify_one();
}
std::future<Admission> Server::submit(std::string body) {
  // std::function needs a copyable callable, so the promise is shared.
  auto done = std::make_shared<std::promise<Admission>>();
  auto result = done->get_future();
  enqueue([done, body = std::move(body)] {
    // admit_frame() reports a bad frame or playlist in its result. Anything
    // else must still resolve the promise: the host loop reads it with get().
    try { done->set_value(admit_frame(body)); }
    catch (const std::exception& e) {
      Admission failed;
      failed.reply = Json{{"v", 1}, {"id", nullptr}, {"error", {{"code", "internal_error"}, {"message", e.what()}}}};
      done->set_value(std::move(failed));
    }
  });
  return result;
}
void Server::admit_loop() {
  for (;;) {
    std::unique_lock lock(admit_mutex_);
    admit_ready_.wait(lock, [&] { return admit_stopping_ || !admit_queue_.empty(); });
    if (admit_stopping_) return;
    auto job = std::move(admit_queue_.front());
    admit_queue_.pop_front();
    lock.unlock();
    job();
    // Destroy what the job owned (a superseded document) before taking the
    // lock again.
    job = nullptr;
  }
}
Server::~Server() {
  // Playback outlives this server; it must not call into a stopped worker.
  protocol_.set_document_disposer(nullptr);
  {
    std::lock_guard lock(admit_mutex_);
    admit_stopping_ = true;
  }
  admit_ready_.notify_one();
  if (admitter_.joinable()) admitter_.join();
  for (const auto& client : clients_) close(client.fd);
  if (listener_ >= 0) { close(listener_); unlink(path_.c_str()); }
  if (lock_ >= 0) close(lock_);
}
bool Server::service(Client& c, Phase phase) {
  const auto now = clock_();
  if (c.waits_for_frame && phase == Phase::frame) {
    c.waits_for_frame = false;
    c.reading = now;
  }
  // Absolute monotonic deadlines: dribbling bytes cannot retain a slot forever.
  if ((!c.protocol.negotiated && now-c.connected >= 5000) ||
      // Not while a frame of this connection is being admitted: later bytes
      // wait behind it by design, for as long as that bounded work takes.
      (!c.input.empty() && !c.waits_for_frame && !c.admitting.valid() && !c.pending && now-c.reading >= 5000) ||
      (!c.output.empty() && now-c.writing >= 5000)) return false;
  // Read until the socket is drained, up to io_budget per pass. One 16 KiB
  // recv per pass, as before, capped intake at about 1 MB/s on a 60 Hz loop,
  // so the 5 s partial-frame deadline cut off any frame over about 4.4 MB
  // (measured on an FF1, feral-file/feral-file#3597). The budget bounds the
  // copying one pass can do; the per-pass message limit below bounds the work.
  // Input is never buffered beyond one whole frame: a peer that sends faster
  // than this loop handles messages waits in the kernel buffer (back-pressure)
  // instead of being disconnected.
  //
  // End of input does not drop what was read before it: draining now reads a
  // request and the peer's shutdown in the same pass, where one recv per pass
  // used to see them in different passes. Requests already buffered still
  // run, their replies are still written, and the connection closes once
  // nothing is left to send.
  char buffer[65536];
  for (size_t taken = 0; !c.eof && taken < io_budget && c.input.size() < max_frame + 4;) {
    const auto room = std::min({sizeof buffer, io_budget - taken, max_frame + 4 - c.input.size()});
    auto n = recv(c.fd, buffer, room, 0);
    if (n == 0) { c.eof = true; break; }
    if (n < 0) {
      if (errno == EINTR) continue;
      if (errno == EAGAIN || errno == EWOULDBLOCK) break;
      return false;
    }
    if (c.input.empty()) c.reading = now;
    c.input.append(buffer, static_cast<size_t>(n));
    taken += static_cast<size_t>(n);
  }
  // Limit work per loop to preserve frame/input responsiveness under a flood.
  // Handled frames are erased once after the loop: erasing each from the front
  // of a buffer that can hold a whole maximum frame would move it up to eight
  // times a pass.
  // Runs one admitted request, or leaves it for the frame phase (false).
  const auto execute = [&](const Admission& admission) {
    const auto& request = admission.request;
    const auto method = request.find("method");
    // These commands require renderer input or enforcement by the worker
    // lifecycle. The request stays pending, in order on this connection; its
    // protocol deadline is still checked when the frame loop resumes.
    if (phase == Phase::swap && method != request.end() &&
        (*method == "artworkPermissions.set" || *method == "policy.set" || *method == "playback.update" ||
         *method == "input.dispatch" || *method == "media.seek")) return false;
    if (c.output.empty()) c.writing = now;
    c.output += frame(protocol_.receive(c.protocol, request, &admission));
    return true;
  };
  size_t consumed = 0;
  // Limit work per loop to preserve frame/input responsiveness under a flood.
  for (int handled = 0; handled < 8 && !c.waits_for_frame;) {
    // A frame being admitted off the loop, then its result, comes before
    // anything later in the input.
    if (c.admitting.valid()) {
      if (c.admitting.wait_for(std::chrono::seconds(0)) != std::future_status::ready) break;
      c.pending = c.admitting.get();
    }
    if (c.pending) {
      // frame() refuses a reply over the frame limit. That must reach the
      // peer as an error, never leave poll(): the host treats an exception
      // from here as fatal. The command may already have run by then.
      try {
        if (c.pending->reply) {
          if (c.output.empty()) c.writing = now;
          c.output += frame(*c.pending->reply);
        } else if (!execute(*c.pending)) { c.waits_for_frame = true; break; }
      } catch (const Error& e) {
        if (c.output.empty()) c.writing = now;
        c.output += frame({{"v", 1}, {"id", nullptr}, {"error", {{"code", e.code}, {"message", e.what()}}}});
      }
      c.pending.reset();
      c.reading = now;
      ++handled;
      if (c.output.size() > 2 * max_frame) return false;
      continue;
    }
    if (c.input.size() - consumed < 4) break;
    uint32_t length = 0;
    for (int i = 0; i < 4; ++i) length = (length << 8) | static_cast<unsigned char>(c.input[consumed + i]);
    if (length == 0 || length > max_frame) return false;
    if (c.input.size() - consumed < length + 4) break;
    // Every frame is admitted the same way, so a request means the same
    // whatever its size. A large one would hold the loop for tens to hundreds
    // of milliseconds, so the worker takes a copy of its bytes; a small one
    // is admitted here. Either way the next turn of this loop runs it.
    if (length >= admission_threshold_) c.admitting = submit(c.input.substr(consumed + 4, length));
    else c.pending = admit_frame(std::string_view(c.input).substr(consumed + 4, length));
    consumed += length + 4;
  }
  if (consumed > 0) c.input.erase(0, consumed);
  // A peer that has ended its input gets its replies but no further events.
  // An event too large for one frame (a version 1 subscriber receives every
  // playlist whole, and a version 2 connection may have cast 16 MiB ones)
  // cannot be sent. poll() must not throw: the host treats that as fatal. The
  // subscriber is closed instead, as one that stopped reading would be; it
  // reconnects and reads the state that fits its protocol version.
  if (!c.eof && c.output.empty()) if (auto event = protocol_.event(c.protocol)) {
    try { c.output = frame(*event); }
    catch (const Error& e) {
      std::cerr << "Closing a subscriber whose state event exceeds the frame: " << e.what() << '\n';
      return false;
    }
    c.writing=now;
  }
  // Write until the socket buffer is full, up to io_budget per pass, for the
  // same reason as reading: a single send per pass moves one kernel buffer
  // (about 200 KiB) a frame, and a large playlist.get reply would otherwise
  // run into the 5 s write deadline.
#ifdef MSG_NOSIGNAL
  constexpr int flags = MSG_NOSIGNAL;
#else
  constexpr int flags = 0;
#endif
  for (size_t given = 0; !c.output.empty() && given < io_budget;) {
    const auto chunk = std::min(c.output.size() - c.sent, io_budget - given);
    auto sent = send(c.fd, c.output.data() + c.sent, chunk, flags);
    if (sent < 0) {
      if (errno == EINTR) continue;
      if (errno == EAGAIN || errno == EWOULDBLOCK) break;
      return false;
    }
    if (sent == 0) break;
    c.sent += static_cast<size_t>(sent);
    given += static_cast<size_t>(sent);
    if (c.sent == c.output.size()) { c.output.clear(); c.sent = 0; }
  }
  // After end of input, close once every reply is out and no whole request is
  // left: the per-pass limit can leave complete requests for the next pass,
  // and a frame held for the frame phase still runs first. An incomplete
  // frame can never complete.
  if (c.eof && c.output.empty() && !c.waits_for_frame && !c.admitting.valid() && !c.pending) {
    bool complete = false;
    if (c.input.size() >= 4) {
      uint32_t length = 0;
      for (int i = 0; i < 4; ++i) length = (length << 8) | static_cast<unsigned char>(c.input[i]);
      complete = c.input.size() >= static_cast<size_t>(length) + 4;
    }
    if (!complete) return false;
  }
  return true;
}
void Server::poll(Phase phase) {
  int fd = accept(listener_, nullptr, nullptr);
  if (fd >= 0) {
    if (clients_.size() >= 8 || !trusted(fd)) close(fd);
    else {
      nonblocking(fd);
      Client client;
      client.fd = fd;
      client.connected = clock_();
      clients_.push_back(std::move(client));
    }
  }
  for (auto it = clients_.begin(); it != clients_.end();) {
    if (service(*it, phase)) ++it;
    else { protocol_.disconnected(it->protocol); close(it->fd); it = clients_.erase(it); }
  }
}

SwapControl::SwapControl(Server& server, Playback& playback, std::chrono::milliseconds progress_limit)
    : server_(server), playback_(playback), progress_limit_(progress_limit), worker_([this] { serve(); }) {}

SwapControl::~SwapControl() {
  {
    std::lock_guard lock(mutex_);
    stopping_ = true;
  }
  changed_.notify_one();
  worker_.join();
}

int64_t SwapControl::poll(Server::Phase phase) {
  const auto now = std::chrono::steady_clock::now().time_since_epoch();
  const auto ms = std::chrono::duration_cast<std::chrono::milliseconds>(now).count();
  playback_.tick(ms, wall_ms());
  server_.poll(phase);
  return ms;
}

bool SwapControl::submit(const std::function<void()>& swap) {
  const auto revision = playback_.revision();
  // Selection, timers and disconnect can synthesize a release. Keep actual
  // seat/CDP delivery on the graphics owner before its next input dispatch.
  playback_.defer_input_release(true);
  {
    std::lock_guard lock(mutex_);
    started_ = std::chrono::steady_clock::now();
  }
  changed_.notify_one();
  std::exception_ptr graphics_error;
  try {
    swap();
  } catch (...) {
    graphics_error = std::current_exception();
  }
  {
    std::lock_guard lock(mutex_);
    started_.reset();
    if (!graphics_error) graphics_error = failure_;
  }
  changed_.notify_one();
  playback_.defer_input_release(false);
  if (graphics_error) std::rethrow_exception(graphics_error);
  return playback_.revision() == revision;
}

void SwapControl::serve() {
  using namespace std::chrono_literals;
  std::unique_lock lock(mutex_);
  try {
    while (!stopping_) {
      changed_.wait(lock, [&] { return stopping_ || started_; });
      if (stopping_) break;
      const auto start = *started_;
      const auto finished = [&] { return stopping_ || started_ != start; };
      // Ordinary swaps complete before this first poll. A permanently stuck
      // swap must eventually stop satisfying the watchdog's liveness check.
      if (changed_.wait_until(lock, start + 25ms, finished)) continue;
      while (!finished() && std::chrono::steady_clock::now() < start + progress_limit_) {
        poll(Server::Phase::swap);
        changed_.wait_for(lock, 5ms, finished);
      }
      changed_.wait(lock, finished);
    }
  } catch (...) {
    failure_ = std::current_exception();
  }
}
}
