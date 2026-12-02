#include "ff/artwork_cache.hpp"
#include <glib.h>
#include <cstdlib>

extern "C" char* ff_gateway_document_url(const char*);
extern "C" char* ff_gateway_url(const char*, const char*);
extern "C" char* ff_observed_gateway_url(const char*, const char*, const char*);
namespace ff {
ArtworkRoute artwork_route(const Json& sources, const Json& item, const std::string& url, bool browser) {
  ArtworkRoute result{url, ""};

  GUri* uri = g_uri_parse(url.c_str(), G_URI_FLAGS_ENCODED, nullptr);
  if (!uri) return result;
  const char* host = g_uri_get_host(uri);
  for (const auto& candidate : sources.value("gatewayHosts", Json::array())) {
    if (!host || g_ascii_strcasecmp(host, candidate.get_ref<const std::string&>().c_str())) continue;
    char* replacement = ff_gateway_url(url.c_str(), sources.value("gateway", "").c_str());
    if (replacement) {
      result.url = replacement;
      std::free(replacement);
    } else result.user_agent = sources.value("userAgent", "");
    break;
  }
  g_uri_unref(uri);
  if (item.contains("ffObservedGateway") && item.at("ffObservedGateway").is_string()) {
    char* observed = ff_observed_gateway_url(item.at("source").get_ref<const std::string&>().c_str(),
        item.at("ffObservedGateway").get_ref<const std::string&>().c_str(), url.c_str());
    if (observed) {
      // A byte probe accepts Filebase HTML even when its CSP prevents the
      // edition from starting. Other observed routes still rescue unavailable CIDs.
      const bool blocks_bootstrap = browser && result.url != url &&
          std::string_view(observed).starts_with("https://ipfs.filebase.io/");
      if (!blocks_bootstrap) {
        result.url = observed;
        result.user_agent.clear();
      }
      std::free(observed);
      return result;
    }
  }
  return result;
}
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
