#include "ff/artwork_cache.hpp"
#include <glib.h>
#include <algorithm>
#include <cstdlib>
#include <vector>

extern "C" char* ff_gateway_document_url(const char*);
extern "C" char* ff_gateway_url(const char*, const char*);
extern "C" char* ff_observed_gateway_url(const char*, const char*, const char*);
namespace ff {
namespace {
std::string take(char* text) {
  std::string out = text ? text : "";
  std::free(text);
  return out;
}
std::string host_of(const std::string& url) {
  GUri* uri = g_uri_parse(url.c_str(), G_URI_FLAGS_ENCODED, nullptr);
  if (!uri) return "";
  std::string host = g_uri_get_host(uri) ? g_uri_get_host(uri) : "";
  g_uri_unref(uri);
  for (auto& c : host) c = g_ascii_tolower(c);
  return host;
}
bool listed(const Json& sources, const std::string& host) {
  for (const auto& candidate : sources.value("gatewayHosts", Json::array()))
    if (candidate.is_string() && !g_ascii_strcasecmp(host.c_str(), candidate.get_ref<const std::string&>().c_str()))
      return true;
  return false;
}
// The route every load starts with: a listed (retired) host's CID path goes
// to the first configured gateway, any other path there gets the configured
// User-Agent, and a route the media-health probe saw serving this content
// (ffObservedGateway) wins over both.
ArtworkRoute first_route(const Json& sources, const Json& item, const std::string& url) {
  ArtworkRoute result{url, ""};
  if (const auto host = host_of(url); !host.empty() && listed(sources, host)) {
    const auto gateways = sources.value("gateways", Json::array());
    auto replacement = gateways.empty() || !gateways.front().is_string()
                           ? std::string()
                           : take(ff_gateway_url(url.c_str(), gateways.front().get_ref<const std::string&>().c_str()));
    if (!replacement.empty()) result.url = replacement;
    else result.user_agent = sources.value("userAgent", "");
  }
  if (item.contains("ffObservedGateway") && item.at("ffObservedGateway").is_string()) {
    auto observed = take(ff_observed_gateway_url(item.at("source").get_ref<const std::string&>().c_str(),
        item.at("ffObservedGateway").get_ref<const std::string&>().c_str(), url.c_str()));
    if (!observed.empty()) return {observed, ""};
  }
  return result;
}
// The gateways a content-addressed source falls back to, in order: every
// configured gateway whose host its first route did not already use. Empty
// for a source that is not `/ipfs/<cid>...`, whose bytes only its own host
// can serve.
std::vector<std::string> fallbacks(const Json& sources, const Json& item) {
  std::vector<std::string> out;
  if (!item.contains("source") || !item.at("source").is_string()) return out;
  const auto& source = item.at("source").get_ref<const std::string&>();
  if (take(ff_gateway_url(source.c_str(), "https://ff-player.invalid")).empty()) return out;
  std::vector<std::string> tried{host_of(first_route(sources, item, source).url)};
  for (const auto& gateway : sources.value("gateways", Json::array())) {
    if (!gateway.is_string()) continue;
    const auto host = host_of(gateway.get<std::string>());
    if (host.empty() || std::find(tried.begin(), tried.end(), host) != tried.end()) continue;
    tried.push_back(host);
    out.push_back(gateway.get<std::string>());
  }
  return out;
}
}  // namespace

size_t artwork_route_attempts(const Json& sources, const Json& item) {
  return 1 + fallbacks(sources, item).size();
}
// Attempt 0 is the first route. Attempt n sends every content-addressed
// request on the work's own host, or on a listed host, to the n-th fallback
// gateway: the page keeps its original URL (the rewrite is invisible to it),
// so a web work's own files, which it asks for relative to that URL, follow
// its document to the gateway that served it. Other requests keep the first
// route.
ArtworkRoute artwork_route(const Json& sources, const Json& item, const std::string& url, size_t attempt) {
  if (attempt > 0) {
    const auto gateways = fallbacks(sources, item);
    const auto host = host_of(url);
    if (attempt <= gateways.size() && !host.empty() &&
        (host == host_of(item.at("source").get<std::string>()) || listed(sources, host))) {
      auto routed = take(ff_gateway_url(url.c_str(), gateways[attempt - 1].c_str()));
      if (!routed.empty()) return {routed, ""};
    }
  }
  return first_route(sources, item, url);
}
std::string gateway_host(const std::string& url) { return host_of(url); }
// A bare CID with a query is navigated in its directory form on every host:
// gateways answer the bare shape with a redirect that drops the query, so an
// edition reads a null hash (contentpath.SlashBeforeQuery). A transparent
// request rewrite does not change document.baseURI either, so the slash has
// to be in the document URL for relative scripts to stay under the CID.
std::string gateway_document_url(const std::string& source) {
  auto normalized = ff_gateway_document_url(source.c_str());
  if (!normalized) return source;
  std::string url(normalized);
  std::free(normalized);
  return url;
}
// ff-player told every web work how the viewer framed it by appending
// `display_mode=fit|crop`; works written for the FF1 read it to choose their
// own layout. Appended exactly as the player did (`&` after any existing `?`,
// even an empty query, and before the fragment), because controld's replay
// and media-health matching strip that exact shape. `data:` text is content.
std::string display_mode_url(const std::string& url, bool fill) {
  if (url.starts_with("data:")) return url;
  const auto fragment = url.find('#');
  const std::string document = url.substr(0, fragment);
  const std::string hint = std::string("display_mode=") + (fill ? "crop" : "fit");
  return document + (document.find('?') == std::string::npos ? "?" : "&") + hint +
         (fragment == std::string::npos ? "" : url.substr(fragment));
}
}
