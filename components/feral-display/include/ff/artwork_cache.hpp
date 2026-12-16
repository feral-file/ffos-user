#pragma once
#include <atomic>
#include <chrono>
#include <condition_variable>
#include <mutex>
#include <optional>
#include <string>
#include <thread>

#include "ff/json.hpp"

namespace ff {
// The host owns these jobs. A renderer receives only its media fd or its
// per-source browser directory, and never sees the shared player cache.
struct ArtworkRoute {
  std::string url, user_agent;
};
// Where a request of a work goes on its `attempt`-th load (gateway.cpp).
// Attempts past the first exist only for a content-addressed source: each
// retries the work on the next configured IPFS gateway after the previous
// one refused it (feral-file#3661). artwork_route_attempts is how many a
// work has, at least one.
ArtworkRoute artwork_route(const Json& sources, const Json& item, const std::string& url, size_t attempt = 0);
size_t artwork_route_attempts(const Json& sources, const Json& item);
// The lower-cased host of a URL, "" when it has none; for logs that must not
// carry a work's path or query.
std::string gateway_host(const std::string& url);

std::string gateway_document_url(const std::string& source);
std::string display_mode_url(const std::string& url, bool fill);

class ArtworkCache {
 public:
  struct Media {
    std::string url, user_agent, key;
    bool lan;
  };
  explicit ArtworkCache(std::string egress);
  ~ArtworkCache();
  ArtworkCache(const ArtworkCache&) = delete;
  ArtworkCache& operator=(const ArtworkCache&) = delete;
  void maintain(const Json& policy);
  void clear();
  void warm(const std::string& owner, const Media& media);
  void stop_warming();
  void retire(const std::string& owner);
  static std::optional<Media> media_request(const std::string& url, const std::string& user_agent,
                                            bool lan);
  static std::string browser_key(const std::string& url, bool lan);
  static void discard_media(const std::string& key);
  static int open_media(const std::string& key, int64_t max_age_days);

 private:
  void run();
  const std::string egress_;
  std::string owner_;
  Json policy_;
  std::optional<Media> pending_;
  std::mutex mutex_;
  std::condition_variable wake_;
  std::atomic<uint64_t> generation_{0};
  bool sweep_ = false, stopping_ = false;
  std::chrono::steady_clock::time_point next_sweep_{};
  std::thread worker_;
};
}  // namespace ff
