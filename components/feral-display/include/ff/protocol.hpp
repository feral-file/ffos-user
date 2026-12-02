#pragma once
#include "ff/playback.hpp"
#include <deque>
#include <functional>
#include <unordered_map>

namespace ff {
struct Connection {
  std::string token = uuid();
  bool negotiated = false;
  bool subscribed = false;
  std::string client;
  uint64_t last_event = 0;
};
class Protocol {
 public:
  explicit Protocol(Playback& playback, bool artwork_permissions = true, bool offline_capsules = false)
      : playback_(playback), artwork_permissions_(artwork_permissions), offline_capsules_(offline_capsules) {}
  Json receive(Connection& connection, const Json& request);
  void set_cache_clear(std::function<void()> clear) { clear_cache_ = std::move(clear); }
  std::optional<Json> event(Connection& connection);
  void disconnected(const Connection& connection);
 private:
  Playback& playback_;
  const bool artwork_permissions_;
  const bool offline_capsules_;
  std::function<void()> clear_cache_;
  struct Receipt { std::string fingerprint; Json response; };
  std::unordered_map<std::string, Receipt> receipts_;
  std::deque<std::string> receipt_order_;
  size_t receipt_bytes_ = 0;
  std::string input_connection_;
};
std::string frame(const Json& value);
}
