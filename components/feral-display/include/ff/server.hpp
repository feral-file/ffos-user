#pragma once
#include "ff/protocol.hpp"
#include <chrono>
#include <condition_variable>
#include <deque>
#include <future>
#include <mutex>
#include <optional>
#include <thread>
#include <vector>
namespace ff {
// Nonblocking bounded I/O on the host loop. No client can hold a UI callback
// waiting for more bytes or block another client while it consumes a reply.
class Server {
 public:
  enum class Phase { frame, swap };
  // A frame of at least `admission_threshold` bytes is parsed, and its
  // playlist validated, on a worker thread (Admission, protocol.hpp); smaller
  // frames are handled inline, where that work is a few milliseconds.
  static constexpr size_t default_admission_threshold = 256 * 1024;
  Server(const std::string& path, Protocol& protocol, std::function<int64_t()> clock = {},
         size_t admission_threshold = default_admission_threshold);
  ~Server();
  void poll(Phase phase = Phase::frame);
 private:
  struct Client {
    int fd = -1;
    Connection protocol;
    std::string input, output;
    size_t sent = 0;
    int64_t connected = 0, reading = 0, writing = 0;
    bool waits_for_frame = false;
    // The peer ended its input; buffered requests still run (Server::service).
    bool eof = false;
    // A large frame being prepared off the loop, then its result until it has
    // run. Later frames of this connection wait behind it, so replies keep
    // their order; other connections are served meanwhile.
    std::future<Admission> admitting;
    std::optional<Admission> pending;
  };
  int listener_ = -1, lock_ = -1;
  std::string path_;
  Protocol& protocol_;
  std::function<int64_t()> clock_;
  std::vector<Client> clients_;
  bool service(Client& client, Phase phase);
  // The worker for what must stay off the host loop: admitting a large frame
  // and freeing a superseded document. One thread: both are rare and
  // CPU-bound, and at most one admission per live connection is queued. A
  // connection dropped while its frame waits leaves that job to run and be
  // discarded.
  const size_t admission_threshold_;
  std::mutex admit_mutex_;
  std::condition_variable admit_ready_;
  std::deque<std::function<void()>> admit_queue_;
  void enqueue(std::function<void()> job);
  bool admit_stopping_ = false;
  std::thread admitter_;
  std::future<Admission> submit(std::string body);
  void admit_loop();
};

// The host normally owns both Playback and Server. While its graphics thread
// is inside submit(), this thread may run the same command dispatcher. Joining
// the last poll before returning restores exclusive ownership to the frame loop.
class SwapControl {
 public:
  SwapControl(Server& server, Playback& playback, std::chrono::milliseconds progress_limit = std::chrono::seconds(20));
  ~SwapControl();
  int64_t poll(Server::Phase phase = Server::Phase::frame);
  // False means a command changed the frame's state during submission.
  bool submit(const std::function<void()>& swap);
 private:
  void serve();
  Server& server_;
  Playback& playback_;
  const std::chrono::milliseconds progress_limit_;
  std::mutex mutex_;
  std::condition_variable changed_;
  std::optional<std::chrono::steady_clock::time_point> started_;
  bool stopping_ = false;
  std::exception_ptr failure_;
  std::thread worker_;
};
}
