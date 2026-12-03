#include "ff/documents.hpp"
#include "ff/sha256.hpp"
#include <algorithm>

namespace ff {
std::shared_ptr<Document> build_document(Json json) {
  auto document = std::make_shared<Document>();
  document->text = json.dump();
  document->digest = sha256_hex(document->text);
  document->json = std::move(json);
  return document;
}
DocumentPtr make_document(Json json) { return build_document(std::move(json)); }

// A playlist always has `items`, so an object whose only member is a string
// `ref` cannot be one.
bool Documents::is_reference(const Json& slot) {
  return slot.is_object() && slot.size() == 1 && slot.contains("ref") && slot["ref"].is_string();
}

Json Documents::intern(Json document) { return intern(make_document(std::move(document))); }

Json Documents::intern(const DocumentPtr& document) { return {{"ref", hold(document)->digest}}; }

DocumentPtr Documents::hold(const DocumentPtr& document) {
  // Equal bytes are one document: keep the copy already shared.
  return held_.emplace(document->digest, document).first->second;
}

DocumentPtr Documents::find(const std::string& digest) const {
  const auto found = held_.find(digest);
  return found == held_.end() ? nullptr : found->second;
}

DocumentPtr Documents::of(const Json& slot) const {
  return is_reference(slot) ? find(slot["ref"].get_ref<const std::string&>()) : nullptr;
}

const Json& Documents::resolve(const Json& slot) const {
  if (!is_reference(slot)) return slot;
  const auto document = find(slot["ref"].get_ref<const std::string&>());
  require(static_cast<bool>(document), "storage_corrupt", "A playlist reference names no held document");
  return document->json;
}

void Documents::retain(const std::vector<std::string>& live) {
  for (auto it = held_.begin(); it != held_.end();) {
    if (std::find(live.begin(), live.end(), it->first) != live.end()) { ++it; continue; }
    dropped_.push_back(std::move(it->second));
    it = held_.erase(it);
  }
}

std::vector<DocumentPtr> Documents::take_unshared() {
  std::vector<DocumentPtr> unshared;
  for (auto it = dropped_.begin(); it != dropped_.end();) {
    if (it->use_count() != 1) { ++it; continue; }
    unshared.push_back(std::move(*it));
    it = dropped_.erase(it);
  }
  return unshared;
}
}
