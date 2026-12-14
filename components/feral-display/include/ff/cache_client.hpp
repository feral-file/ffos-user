#pragma once
#include <atomic>
#include <deque>
#include <memory>
#include <mutex>

#include "ff/json.hpp"
namespace ff {
struct CaptureSnapshot {
  Json record;
  // Bound to the same immutable resources as the occurrence. Zero means
  // no online deadline (including an offline selection).
  int64_t online_until = 0;
  bool offline_only = false;
  std::string root, file_entry, entry_mime;
  Json render_item(const Json& signed_item) const {
    auto item = signed_item;
    if (!file_entry.empty()) item["source"] = file_entry;
    if (!entry_mime.empty()) item["mimeType"] = entry_mime;
    return item;
  }
  ~CaptureSnapshot();
};
struct CacheReply {
  std::string session, request, error;
  bool policy = false;
  Json metadata;
  std::shared_ptr<const CaptureSnapshot> capture;
  std::string body;
  std::string replay_mode(bool online) const;
};
struct CacheInbox {
  std::atomic<bool> active{true};
  std::mutex mutex;
  std::deque<CacheReply> replies;
  size_t outstanding = 0; // queued + running + completed but not consumed
  std::deque<CacheReply> take() {
    std::lock_guard lock(mutex);
    std::deque<CacheReply> result;
    result.swap(replies);
    outstanding -= result.size();
    return result;
  }
};
bool cache_request(const std::shared_ptr<CacheInbox>& inbox, const std::string& socket,
                   const std::string& session, const std::string& request, const Json& params,
                   bool open_file = false, bool policy = false, std::shared_ptr<const CaptureSnapshot> capture = {});
std::string base64(const std::string& bytes);
}  // namespace ff
