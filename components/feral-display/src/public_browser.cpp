#include "ff/public_browser.hpp"
#include "ff/plain_text_layout.hpp"
#include "ff/webgl_texture_ceiling.hpp"
#include "ff/webgl_video_upload.hpp"
#include "ff/sketch_startup.hpp"
#include "ff/video_decode_fallback.hpp"

#include <fcntl.h>
#include <glib.h>
#include "ff/artwork_cache.hpp"
#include <linux/input-event-codes.h>
#include <spawn.h>
#include <sys/wait.h>
#include <unistd.h>

#include <algorithm>
#include <csignal>
#include <ctime>
#include <strings.h>
#include <filesystem>
#include <fstream>
#include <iostream>

#include "ff/display.hpp"
#include "ff/media_kind.hpp"
#include "ff/profile_gc.hpp"
extern char** environ;
namespace ff {
namespace {
struct Retired {
  pid_t pid;
  std::string profile;
};
std::vector<Retired> retiring;
int high_fd(int fd) {
  int result = fcntl(fd, F_DUPFD_CLOEXEC, 16);
  close(fd);
  require(result >= 0, "browser_spawn", "Cannot reserve engine descriptor");
  return result;
}
}  // namespace
void reap_public_browsers() {
  for (auto it = retiring.begin(); it != retiring.end();) {
    auto r = waitpid(it->pid, nullptr, WNOHANG);
    if (r == it->pid || (r < 0 && errno == ECHILD)) {
      retire_browser_profile(it->profile);
      it = retiring.erase(it);
    } else
      ++it;
  }
}
PublicBrowser::PublicBrowser(Playback& p, Presentation& ui, Occurrence o,
                             const std::string& launcher, const std::string& profile,
                             const std::string& bundle_root, const std::string& resources,
                             bool decoration, bool debugger, const std::string& cache_mode,
                             bool render_ahead, Json streams, std::shared_ptr<const CaptureSnapshot> capture,
                             bool software_video)
    : id(o.id),
      max_submissions_(render_ahead ? 2 : 1),
      playback_(p),
      presentation_(ui),
      occurrence_(std::move(o)),
      profile_(profile),
      offline_(!p.online() || cache_mode == "isolated" ||
               virtual_cache_source(occurrence_.item.at("source"))),
      bundle_root_(bundle_root) {
  resources_ = resources;
  mixed_cache_ = cache_mode == "mixed";
  capture_replay_ = cache_mode == "isolated";
  restart_on_online_ = !p.online() && cache_mode != "isolated" &&
                       !virtual_cache_source(occurrence_.item.at("source"));
  decoration_ = decoration;
  software_video_ = software_video;
  navigation_url_ = occurrence_.item.at("source").get<std::string>();
  try {
    std::filesystem::create_directories(profile_);
    auto source = occurrence_.item.at("source").get<std::string>();
    capture_ = std::move(capture);
    if (!offline_ && !capture_) {
      const auto route = artwork_route(playback_.artwork_sources(), occurrence_.item, source);
      gateway_attempts_ = artwork_route_attempts(playback_.artwork_sources(), occurrence_.item);
      // A document a gateway may serve has its edition bootstrap checked: a
      // gateway's CSP can block it, and another gateway may serve it intact.
      routed_document_ = route.url != source || gateway_attempts_ > 1;
      navigation_url_ = gateway_document_url(source);
    }
    if (capture_ && !capture_->file_entry.empty())
      navigation_url_ = capture_->file_entry;
    // Online mixed-mode misses must reach the live origin without passing
    // through a registered capture handler. Large GETs use the live path in
    // that mode; offline and explicitly isolated occurrences use the stream.
    if (offline_) streams_ = std::move(streams);
    const auto render_item = capture_ ? capture_->render_item(occurrence_.item) : occurrence_.item;
    auto path = navigation_url_.substr(0, navigation_url_.find_first_of("?#"));
    std::transform(path.begin(), path.end(), path.begin(),
                   [](unsigned char c) { return std::tolower(c); });
    bundled_ = decoration_ || (cache_mode != "liveDocument" && (render_item.value("mimeType", "").starts_with("model/") ||
               path.ends_with(".glb") || path.ends_with(".gltf")));
    // Every web work loaded over http(s) gets the hint, live or replayed, so
    // a work does not change layout between its first play and a cached one.
    // A model is drawn by the bundled renderer and a capsule is pinned for
    // off-device reproduction: neither takes it. Captures are stored under the unhinted
    // URL, which the replay lookup below goes back to.
    const bool capsule_entry = capture_ && !capture_->file_entry.empty();
    if (!bundled_ && !capsule_entry &&
        (navigation_url_.starts_with("http://") || navigation_url_.starts_with("https://"))) {
      hinted_fill_ = occurrence_.display.value("scaling", "fit") == "fill";
      unhinted_request_ = navigation_url_.substr(0, navigation_url_.find('#'));
      navigation_url_ = display_mode_url(navigation_url_, *hinted_fill_);
      // A request URL carries no fragment; compare and look up without it.
      hinted_request_ = navigation_url_.substr(0, navigation_url_.find('#'));
    }
    first_navigation_url_ = navigation_url_;
    if (!streams_.empty()) {
      // The launcher reads this file before entering the fresh sandbox. The
      // worker's stream handler matches the request URL exactly, and a large
      // document is requested under its hinted URL: list it under both.
      auto staged = streams_;
      if (!hinted_request_.empty() && streams_.contains(unhinted_request_))
        staged[hinted_request_] = streams_.at(unhinted_request_);
      std::ofstream index(profile_ + "/stream-index.json");
      index << staged;
      index.close();
      require(!index.fail(), "bundle", "Cannot stage capture stream index");
    }
    bundle_prefix_ = "https://ff-player.internal/" + uuid() + "/";
    auto bounds = presentation_.bounds(occurrence_.display);
    server_ = ff_browser_server_create();
    require(server_, "browser_compositor", "Cannot initialize private Wayland compositor");
    require(ff_browser_server_listen(server_, (profile_ + "/wayland").c_str()) == 0,
            "browser_compositor", "Cannot bind private Wayland socket");
    view_ = ff_browser_view_create(server_, bounds.width, bounds.height, nullptr);
    require(view_, "browser_compositor", "Cannot initialize artwork view");
    int incoming[2], outgoing[2];
    require(pipe2(incoming, O_CLOEXEC | O_NONBLOCK) == 0, "browser_spawn",
            "Cannot create engine command pipe");
    require(pipe2(outgoing, O_CLOEXEC | O_NONBLOCK) == 0, "browser_spawn",
            "Cannot create engine event pipe");
    writer_ = high_fd(incoming[1]);
    reader_ = high_fd(outgoing[0]);
    int child_read = high_fd(incoming[0]), child_write = high_fd(outgoing[1]);
    // Chromium expects blocking child pipe endpoints. Host endpoints stay
    // nonblocking so a wedged engine cannot monopolize the command loop.
    fcntl(child_read, F_SETFL, fcntl(child_read, F_GETFL) & ~O_NONBLOCK);
    fcntl(child_write, F_SETFL, fcntl(child_write, F_GETFL) & ~O_NONBLOCK);
    posix_spawn_file_actions_t actions;
    posix_spawn_file_actions_init(&actions);
    posix_spawn_file_actions_adddup2(&actions, child_read, 3);
    posix_spawn_file_actions_adddup2(&actions, child_write, 4);
    posix_spawnattr_t attr;
    posix_spawnattr_init(&attr);
    posix_spawnattr_setflags(&attr, POSIX_SPAWN_SETPGROUP);
    posix_spawnattr_setpgroup(&attr, 0);
    const auto& permissions = p.global_policy();
    auto cache_key = !cache_mode.empty() ? "" : ArtworkCache::browser_key(source, permissions.at("localNetwork") == true);
    auto cache_bytes = std::to_string(permissions.at("cache").at("maxBytes").get<int64_t>());
    auto cache_days = std::to_string(permissions.at("cache").at("maxAgeDays").get<int>());
    char* args[] = {const_cast<char*>(launcher.c_str()), const_cast<char*>("--launch-browser"), const_cast<char*>(profile_.c_str()),
                    const_cast<char*>(offline_ ? "offline" : "online"),
                    const_cast<char*>(debugger ? "debug" : "normal"),
                    const_cast<char*>(permissions.at("localNetwork") == true ? "lan" : "public"),
                    const_cast<char*>(permissions.at("autoplay") == true ? "auto" : "gesture"),
                    cache_key.data(), cache_bytes.data(), cache_days.data(), const_cast<char*>((capture_ ? capture_->root : bundle_root_).c_str()),
                    const_cast<char*>(software_video_ ? "software-video" : "hardware-video"),
                    nullptr};
    int rc = posix_spawn(&pid_, launcher.c_str(), &actions, &attr, args, environ);
    posix_spawnattr_destroy(&attr);
    posix_spawn_file_actions_destroy(&actions);
    close(child_read);
    close(child_write);
    require(rc == 0, "browser_spawn", "Cannot launch public Chromium: " + std::to_string(rc));
    send("Browser.setDownloadBehavior", {{"behavior", "deny"}});
    auto set_permission = [&](const char* name, bool allowed) {
      send("Browser.setPermission", {{"permission", {{"name", name}}},
                                     {"setting", allowed ? "granted" : "denied"}});
    };
    for (auto name : {"geolocation","camera","microphone","notifications"})
      set_permission(name, permissions.at(name).get<bool>());
    set_permission("local-network", permissions.at("localNetwork").get<bool>());
    set_permission("loopback-network", false);
    send("Browser.getVersion", Json::object(), "",
         [this](const Json& value) {
           playback_.engine_status(id, value);
           send("Target.setAutoAttach",
                {{"autoAttach", true}, {"waitForDebuggerOnStart", true}, {"flatten", true}});
         });
  } catch (...) {
    if (pid_ > 0) {
      kill(-pid_, SIGKILL);
      retiring.push_back({pid_, profile_});
    }
    if (writer_ >= 0) close(writer_);
    if (reader_ >= 0) close(reader_);
    if (server_) ff_browser_server_destroy(server_);
    if (pid_ <= 0) retire_browser_profile(profile_);
    throw;
  }
}
PublicBrowser::~PublicBrowser() {
  cache_->active = false;
  if (pid_ > 0) {
    kill(-pid_, SIGKILL);
    retiring.push_back({pid_, profile_});
  }
  if (writer_ >= 0) close(writer_);
  if (reader_ >= 0) close(reader_);
  presentation_.destroy(frames.capture);
  presentation_.destroy(frames.shown);
  if (server_) ff_browser_server_destroy(server_);
  // Profiles contain only this occurrence's browser state, no application data.
  // Garbage collection belongs off the presentation loop; leave them for the
  // bounded startup sweeper rather than synchronously deleting a large cache.
}
void PublicBrowser::send(const std::string& method, Json params, const std::string& session,
                         std::function<void(const Json&)> reply) {
  require(writes_.size() < 256 && replies_.size() < 256, "browser_backpressure",
          "Public engine command queue exceeded limit");
  if (params.is_null()) params = Json::object();
  Json request = {{"id", ++sequence_}, {"method", method}, {"params", params}};
  if (!session.empty()) request["sessionId"] = session;
  auto data = request.dump();
  require(data.size() < 48 * 1024 * 1024, "browser_limit", "Engine command exceeds limit");
  require(queued_bytes_ + data.size() < 64 * 1024 * 1024, "browser_backpressure",
          "Engine output exceeds 64 MiB");
  queued_bytes_ += data.size() + 1;
  data.push_back('\0');
  writes_.push_back({std::move(data), 0, method == "Page.getLayoutMetrics"});
  replies_.emplace(sequence_,
                   Reply{method, session, reply ? std::move(reply) : [](const Json&) {}});
}
void PublicBrowser::navigate() {
  send("Page.navigate",
       {{"url", bundled_ ? Json(bundle_prefix_ + (decoration_ ? "setup-artwork/index.html" : "index.html"))
                         : Json(navigation_url_)}},
       session_, [this, attempt = gateway_attempt_](const Json& result) {
         // A reply about a load abandoned for the next gateway is stale.
         if (attempt != gateway_attempt_) return;
         const auto error = result.value("errorText", "");
         if (!error.empty() && resolved_native_mime.empty() && resolved_model_mime.empty() &&
             next_gateway(error))
           return;
         navigation_error_ = error;
       });
}
// A content-addressed work whose gateway refused it (an HTTP error, a failed
// load, a bootstrap the gateway's CSP blocked) loads again on the next
// configured gateway instead of failing (feral-file#3661). The page keeps
// its URL; only the routing of its requests changes (artwork_route). One
// occurrence walks the list once, so a work no gateway serves still fails
// after gateway_attempts_ loads and Playback's recovery takes over.
bool PublicBrowser::next_gateway(const std::string& reason, const std::string& loader) {
  if (failed_ || bundled_ || decoration_ || offline_ || capture_ || session_.empty() ||
      gateway_attempt_ + 1 >= gateway_attempts_)
    return false;
  const auto& sources = playback_.artwork_sources();
  const auto& source = occurrence_.item.at("source").get_ref<const std::string&>();
  const auto refused = gateway_host(artwork_route(sources, occurrence_.item, source, gateway_attempt_).url);
  ++gateway_attempt_;
  std::cerr << "browser: " << id << ": " << reason << " from " << refused << "; loading it from "
            << gateway_host(artwork_route(sources, occurrence_.item, source, gateway_attempt_).url)
            << " (gateway " << gateway_attempt_ + 1 << " of " << gateway_attempts_ << ")\n";
  if (!loader.empty()) abandoned_loaders_.insert(loader);
  routed_document_ = true;
  main_document_request_.clear();
  navigation_error_.clear();
  initial_response_seen_ = loaded_ = checking_bootstrap_ = check_sketch_startup_ = false;
  started_ = std::chrono::steady_clock::now();
  navigation_url_ = first_navigation_url_;
  // What the refused load observed is not the work's resource set.
  observed_in_flight_.clear();
  observed_index_.clear();
  observed_resources_ = Json::array();
  observed_payload_bytes_ = 0;
  observed_incomplete_ = false;
  observed_entry_.clear();
  navigate();
  return true;
}
void PublicBrowser::fail(const std::string& error) {
  if (failed_) return;
  failed_ = true;
  if (!decoration_) playback_.failed(id, error);
  if (pid_ > 0) kill(-pid_, SIGKILL);
}
void PublicBrowser::check_sketch_startup() {
  if (!check_sketch_startup_) return;
  check_sketch_startup_ = false;
  send("Runtime.evaluate", {{"expression", sketch_startup_expression}, {"returnByValue", true},
                            {"throwOnSideEffect", true}, {"silent", true}, {"timeout", 150}},
       session_, [this, generation = document_generation_](const Json& reply) {
         if (generation != document_generation_ || reply.contains("exceptionDetails")) return;
         const auto state = sketch_startup_state(reply.value("result", Json::object()).value("value", Json()));
         // Global-mode p5 can wait for translations after document load.
         // Instance-mode artwork can legitimately keep the global instance null.
         check_sketch_startup_ = state == SketchStartup::pending ||
             (state == SketchStartup::awaiting_instance &&
              std::chrono::steady_clock::now() - loaded_at_ < std::chrono::seconds(30));
         if (state == SketchStartup::failed) {
           std::fprintf(stderr, "Artwork %s: p5 setup incomplete with negative preload count and zero draws\n",
                        id.c_str());
           throw Error("sketch_startup", "Artwork could not finish sketch setup before its first frame");
         }
       });
}
bool PublicBrowser::is_eligible_observed_request(const std::string& raw_url,
                                                 const std::string& raw_method) const {
  if (raw_url.empty() || raw_url.size() > 8192) return false;
  auto hash = raw_url.find('#');
  std::string url = hash == std::string::npos ? raw_url : raw_url.substr(0, hash);
  if (!hinted_request_.empty() && url == hinted_request_) url = unhinted_request_;
  if (!url.starts_with("http://") && !url.starts_with("https://")) return false;
  auto uri = g_uri_parse(url.c_str(), G_URI_FLAGS_ENCODED, nullptr);
  if (!uri) return false;
  const char* host_c = g_uri_get_host(uri);
  std::string host = host_c ? host_c : "";
  g_uri_unref(uri);
  std::transform(host.begin(), host.end(), host.begin(), [](unsigned char c) { return g_ascii_tolower(c); });
  if (host.empty() || host == "localhost" || host.ends_with(".localhost") || host == "::1" ||
      host.starts_with("127.") || host == "ff-player.internal" || host.ends_with(".invalid"))
    return false;
  std::string method = raw_method.empty() ? "GET" : raw_method;
  std::transform(method.begin(), method.end(), method.begin(), [](unsigned char c) { return g_ascii_toupper(c); });
  return method == "GET" || method == "HEAD" || method == "OPTIONS";
}
void PublicBrowser::record_observed_resource(const std::string& raw_url, const std::string& raw_method,
                                             int status, const std::string& raw_redirect,
                                             const std::string& mime, const Json& raw_headers) {
  static constexpr size_t kMaxObservedPayloadBytes = 256 * 1024;
  if (!is_eligible_observed_request(raw_url, raw_method)) return;
  auto strip_fragment = [](const std::string& u) {
    auto hash = u.find('#');
    return hash == std::string::npos ? u : u.substr(0, hash);
  };
  std::string url = strip_fragment(raw_url);
  if (!hinted_request_.empty() && url == hinted_request_) url = unhinted_request_;
  std::string method = raw_method.empty() ? "GET" : raw_method;
  std::transform(method.begin(), method.end(), method.begin(), [](unsigned char c) { return g_ascii_toupper(c); });
  if (status < 200 || status >= 400) {
    if (status >= 400) observed_incomplete_ = true;
    return;
  }

  std::string redirect_to;
  if (!raw_redirect.empty()) {
    redirect_to = strip_fragment(raw_redirect);
    if (!hinted_request_.empty() && redirect_to == hinted_request_) redirect_to = unhinted_request_;
    if (redirect_to.size() > 8192) {
      observed_incomplete_ = true;
      return;
    }
  }

  Json entry = {{"url", url}, {"method", method}, {"status", status}};
  if (!redirect_to.empty()) entry["redirectTo"] = redirect_to;
  if (!mime.empty() && mime.size() <= 256) entry["mimeType"] = mime;
  // Carry bounded original response headers ONLY for OPTIONS preflights and
  // 3xx redirects (the two response types CaptureObserved does not refetch over
  // HTTP). GET/HEAD 2xx responses are refetched directly, where captureBodyHeaders
  // records the exact headers on disk without bloating player snapshots.
  const bool needs_wire_headers =
      method == "OPTIONS" || (status >= 300 && status < 400 && !redirect_to.empty());
  if (needs_wire_headers && raw_headers.is_object()) {
    Json headers = Json::object();
    bool ok = true;
    size_t total_bytes = 0;
    for (const auto& [name, val] : raw_headers.items()) {
      if (!val.is_string()) continue;
      const auto& s = val.get_ref<const std::string&>();
      if (name.find_first_of("\r\n:") != std::string::npos || s.find('\r') != std::string::npos) {
        ok = false;
        break;
      }
      total_bytes += name.size() + s.size();
      if (headers.size() >= 128 || total_bytes > 64 * 1024) {
        ok = false;
        break;
      }
      headers[name] = s;
    }
    if (ok) {
      entry["headers"] = std::move(headers);
    } else {
      observed_incomplete_ = true;
    }
  }

  const size_t entry_bytes = entry.dump().size() + 2;
  const auto key = method + "\n" + url;
  if (auto it = observed_index_.find(key); it != observed_index_.end()) {
    const size_t prev_bytes = observed_resources_[it->second].dump().size() + 2;
    const size_t next_total = observed_payload_bytes_ - prev_bytes + entry_bytes;
    if (next_total > kMaxObservedPayloadBytes) {
      observed_incomplete_ = true;
      return;
    }
    observed_payload_bytes_ = next_total;
    observed_resources_[it->second] = std::move(entry);
  } else {
    if (observed_resources_.size() >= 512 ||
        observed_payload_bytes_ + entry_bytes > kMaxObservedPayloadBytes) {
      observed_incomplete_ = true;
      return;
    }
    observed_payload_bytes_ += entry_bytes;
    observed_index_[key] = observed_resources_.size();
    observed_resources_.push_back(std::move(entry));
  }
  last_observed_at_ = std::chrono::steady_clock::now();
}
void PublicBrowser::continue_live(const std::string& request, const std::string& session, const Json& network) {
  auto url = network.at("url").get<std::string>();
  auto route = artwork_route(playback_.artwork_sources(), occurrence_.item, url, gateway_attempt_);
  Json params = {{"requestId", request}};
  if (route.url != url) params["url"] = route.url;
  if (!route.user_agent.empty()) {
    Json headers = Json::array();
    for (const auto& [name,value] : network.at("headers").items())
      if (strcasecmp(name.c_str(), "User-Agent")) headers.push_back({{"name",name},{"value",value}});
    headers.push_back({{"name","User-Agent"},{"value",route.user_agent}});
    params["headers"] = headers;
  }
  send("Fetch.continueRequest", params, session);
}
bool PublicBrowser::continue_mixed_request(const std::string& session, const std::string& request) {
  auto pending = mixed_requests_.extract(session + "\n" + request);
  if (pending.empty()) return false;
  ++cache_misses_;
  continue_live(request, session, pending.mapped());
  return true;
}
void PublicBrowser::message(const Json& m) {
  if (m.contains("id")) {
    auto it = replies_.find(m["id"].get<uint64_t>());
    if (it != replies_.end()) {
      auto reply = std::move(it->second);
      replies_.erase(it);
      if (m.contains("error")) {
        auto text = m.at("error").value("message", "");
        // This optional read may race navigation or a disabled scripting
        // context. Only an affirmative bootstrap result can fail an artwork.
        if (reply.method == "Runtime.evaluate") {
          reply.callback(Json{{"exceptionDetails", m.at("error")}});
          return;
        }
        // A short-lived worker/popup can close while its typed setup is queued.
        // Its stale session cannot invalidate the main artwork document.
        if (reply.session != session_ &&
            (text == "Inspected target navigated or closed" || text.starts_with("Session closed")))
          return;
        if ((reply.method == "Fetch.continueRequest" || reply.method == "Fetch.fulfillRequest" ||
             reply.method == "Fetch.failRequest") &&
            text.find("Invalid InterceptionId") != std::string::npos)
          return;
        throw Error("browser_protocol", reply.method + ": " + m.at("error").dump());
      }
      reply.callback(m.value("result", Json::object()));
    }
    return;
  }
  auto method = m.value("method", "");
  const auto p = m.value("params", Json::object());
  auto session = m.value("sessionId", "");
  auto enable_interception = [&](const std::string& child) {
    Json patterns = Json::array();
    if (bundled_ || mixed_cache_ || capture_replay_) {
      patterns.push_back({{"urlPattern", "*"}});
    } else {
      auto hosts = playback_.artwork_sources().value("gatewayHosts", Json::array());
      // The work's own host is routed when the probe saw another gateway
      // serve it, and whenever a later load may move it to another gateway.
      if (occurrence_.item.contains("ffObservedGateway") || gateway_attempts_ > 1) {
        auto source = occurrence_.item.at("source").get<std::string>();
        auto uri = g_uri_parse(source.c_str(), G_URI_FLAGS_ENCODED, nullptr);
        if (uri && g_uri_get_host(uri)) hosts.push_back(g_uri_get_host(uri));
        if (uri) g_uri_unref(uri);
      }
      for (const auto& host : hosts) {
        auto authority = host.get<std::string>();
        patterns.push_back({{"urlPattern", "*://" + authority + "/*"}});
        patterns.push_back({{"urlPattern", "*://" + authority + ":*/*"}});
      }
    }
    if (!patterns.empty()) send("Fetch.enable", {{"patterns", patterns}}, child);
  };
  auto enable_webgl = [&](const std::string& child) {
    // Install in the artwork's world after Page.enable and before its first script.
    send("Page.addScriptToEvaluateOnNewDocument", {{"source", webgl_texture_ceiling}}, child);
    if (!software_video_) {
      send("Page.addScriptToEvaluateOnNewDocument", {{"source", webgl_video_upload}}, child);
      // Keep the console-triggered fallback for uploads we cannot stage.
      send("Log.enable", {}, child);
    }
  };
  if (method == "Page.javascriptDialogOpening") {
    send("Page.handleJavaScriptDialog", {{"accept", false}}, session);
  } else if (method == "Target.attachedToTarget") {
    auto child = p.at("sessionId").get<std::string>();
    auto type = p.at("targetInfo").value("type", "");
    if (type == "page" && session_.empty()) {
      session_ = child;
      send("Page.enable", {}, child);
      send("Page.addScriptToEvaluateOnNewDocument",
           {{"source", plain_text_layout}, {"worldName", "ff-plain-text-layout"}}, child);
      enable_webgl(child);
      send("Network.enable", {}, child);
      if (routed_document_) {
        send("Audits.enable", {}, child);
        send("Runtime.enable", {}, child);
      }
      send("Page.setLifecycleEventsEnabled", {{"enabled", true}}, child);
      enable_interception(child);
      send("Target.setAutoAttach",
           {{"autoAttach", true}, {"waitForDebuggerOnStart", true}, {"flatten", true}}, child);
      send("Runtime.runIfWaitingForDebugger", {}, child);
      // Request events can precede the navigate reply. Identify the root
      // frame before starting the load so child documents cannot claim it.
      if (!bundled_) {
        // A page that paints no background of its own shows the stage colour,
        // as it did inside the 3.1.0 player's transparent frame. Chromium's
        // default is white, which flashes during the fade and stays behind
        // transparent works.
        apply_page_background();
      }
      send("Page.getFrameTree", {}, child, [this, child](const Json& tree) {
        main_frame_ = tree.at("frameTree").at("frame").at("id").get<std::string>();
        navigate();
      });
    } else if (type == "page") {
      // Popups never become device windows, including script-created blank tabs.
      send("Target.closeTarget", {{"targetId", p.at("targetInfo").at("targetId")}});
    } else {
      if (offline_ && (type == "service_worker")) {
        ++unsupported_worker_targets_;
        cache_coverage_ = false;
        playback_.runtime_notice(
            id,
            "Service-worker execution is not available through this offline replay adapter. "
            "Dedicated-worker resource replay is tested; service-worker dependencies remain "
            "unverified.");
      }
      // An out-of-process frame is its own target and draws on the same GPU.
      const auto& target_info = p.at("targetInfo");
      if (type == "iframe") {
        enable_interception(child);
        send("Page.enable", {}, child);
        enable_webgl(child);
        send("Target.setAutoAttach",
             {{"autoAttach", true}, {"waitForDebuggerOnStart", true}, {"flatten", true}}, child);
        if (!offline_ && !capture_ && !bundled_ && !decoration_) {
          send("Network.enable", {}, child, [this, child](const Json&) {
            send("Runtime.runIfWaitingForDebugger", {}, child);
          });
        } else {
          send("Runtime.runIfWaitingForDebugger", {}, child);
        }
      } else if (!offline_ && !capture_ && !bundled_ && !decoration_ &&
                 (type == "worker" || type == "dedicated_worker" || type == "shared_worker")) {
        // Dedicated workers load their entry script before attaching and issue
        // runtime fetches on their own target session; record the worker script
        // URL and enable Network before resuming so worker dependencies are
        // captured for offline replay (feral-file#3635).
        const auto worker_url = target_info.value("url", "");
        if (!worker_url.empty()) {
          record_observed_resource(worker_url, "GET", 200, "", "application/javascript", Json::object());
        }
        send("Target.setAutoAttach",
             {{"autoAttach", true}, {"waitForDebuggerOnStart", true}, {"flatten", true}}, child);
        send("Network.enable", {}, child, [this, child](const Json&) {
          send("Runtime.runIfWaitingForDebugger", {}, child);
        });
      } else {
        send("Runtime.runIfWaitingForDebugger", {}, child);
      }
    }
  } else if (routed_document_ && session == session_ && method == "Runtime.executionContextCreated") {
    const auto& context = p.at("context");
    const auto aux = context.value("auxData", Json::object());
    if (aux.value("isDefault", false) && aux.value("frameId", "") == main_frame_)
      main_world_ = context.at("id");
  } else if (routed_document_ && session == session_ && method == "Runtime.exceptionThrown") {
    const auto& details = p.at("exceptionDetails");
    if (main_world_ && details.value("executionContextId", 0) == main_world_ &&
        details.value("exception", Json::object()).value("className", "") == "ReferenceError") {
      const auto description = details.at("exception").value("description", "");
      if (description.starts_with("ReferenceError: fxhash is not defined") ||
          description.starts_with("ReferenceError: fxrand is not defined"))
        missing_init_binding_ = true;
    }
  } else if (routed_document_ && session == session_ && method == "Audits.issueAdded") {
    const auto& issue = p.at("issue");
    if (issue.value("code", "") == "ContentSecurityPolicyIssue") {
      const auto policy = issue.at("details").value("contentSecurityPolicyIssueDetails", Json::object());
      if (!policy.value("isReportOnly", true) &&
          policy.value("contentSecurityPolicyViolationType", "") == "kInlineViolation" &&
          policy.value("violatedDirective", "").starts_with("script-src") &&
          policy.value("sourceCodeLocation", Json::object()).value("url", "") == navigation_url_)
        blocked_init_script_ = true;
    }
  } else if (method == "Log.entryAdded") {
    if (!software_video_ && !software_video_needed_ && webgl_video_upload_failed(p.value("entry", Json::object()))) {
      software_video_needed_ = true;
      std::cerr << "browser: WebGL cannot read hardware-decoded video; restarting " << id
                << " with software decoding\n";
    }
  } else if (method == "Page.frameNavigated" && session == session_) {
    const auto& frame = p.at("frame");
    if (!frame.contains("parentId") && !abandoned_loaders_.contains(frame.value("loaderId", ""))) {
      ++document_generation_;
      checking_bootstrap_ = false;
      loaded_ = false;
      started_ = std::chrono::steady_clock::now();
      check_sketch_startup_ = false;
      main_world_ = 0;
      missing_init_binding_ = blocked_init_script_ = false;
      main_frame_ = frame.at("id").get<std::string>();
      document_url_ = frame.at("url").get<std::string>() + frame.value("urlFragment", "");
    }
  } else if (method == "Page.navigatedWithinDocument" && session == session_ &&
             p.value("frameId", "") == main_frame_) {
    document_url_ = p.at("url").get<std::string>();
  } else if (method == "Fetch.requestPaused") {
    auto request = p.at("requestId").get<std::string>();
    auto network = p.at("request");
    auto url = network.value("url", "");
    if (bundled_request(p, session)) return;
    if (!url.starts_with("http://") && !url.starts_with("https://")) {
      send("Fetch.continueRequest", {{"requestId", request}}, session);
      return;
    }
    const bool local_chain = virtual_cache_source(url);
    const bool replay = capture_replay_ || local_chain || mixed_cache_;
    if (!replay) {
      continue_live(request, session, network);
      return;
    }
    Json query = {{"source", occurrence_.item.at("source")},
                  {"url", url == hinted_request_ ? unhinted_request_ : url},
                  {"method", network.value("method", "GET")},
                  {"online", !offline_},
                  {"headers", network.value("headers", Json::object())}};
    if (mixed_cache_ && !offline_ && !local_chain)
      mixed_requests_[session + "\n" + request] = query;
    if (cache_queue_.size() + cache_reading_ >= 64) {
      if (continue_mixed_request(session, request)) return;
      send("Fetch.failRequest", {{"requestId", request}, {"errorReason", "InsufficientResources"}}, session);
    } else {
      cache_queue_.push_back({session, request, std::move(query)});
    }
  } else if (method == "Network.dataReceived") {
    // Any frame's bytes count: a slow sub-resource is still a loading work.
    // Before `load` this also holds off the 30 s navigation deadline below;
    // Playback bounds the wait (60 s without bytes, 5 minutes in all).
    playback_.progress(id);
    if (!loaded_) started_ = std::chrono::steady_clock::now();
  } else if (method == "Network.requestWillBeSent") {
    const auto req_id = p.value("requestId", "");
    const auto& req_obj = p.value("request", Json::object());
    const auto req_url = req_obj.value("url", "");
    const auto req_method = req_obj.value("method", "GET");
    if (!offline_ && !capture_ && !bundled_ && !decoration_ && !live_observed_emitted_ && !req_id.empty()) {
      const auto key = session + "\n" + req_id;
      if (p.contains("redirectResponse")) {
        if (auto it = observed_in_flight_.find(key); it != observed_in_flight_.end()) {
          const auto& redir = p.at("redirectResponse");
          const auto prev_url = redir.value("url", "");
          const auto prev_status = redir.value("status", 0);
          const auto prev_method = it->second.method;
          observed_in_flight_.erase(it);
          if (!prev_url.empty() && prev_status >= 300 && prev_status < 400 && !req_url.empty()) {
            record_observed_resource(prev_url, prev_method, prev_status, req_url, "",
                                     redir.value("headers", Json::object()));
          }
        }
      }
      if (is_eligible_observed_request(req_url, req_method)) {
        if (observed_in_flight_.size() < 2048) {
          observed_in_flight_[key] = {req_url, req_method};
          last_observed_at_ = std::chrono::steady_clock::now();
        } else {
          observed_incomplete_ = true;
        }
      }
    }
    if (session == session_ && p.value("type", "") == "Document" && p.value("frameId", "") == main_frame_) {
      main_document_request_ = req_id;
      if (p.contains("redirectResponse") && p.at("redirectResponse").value("url", "") == navigation_url_)
        navigation_url_ = req_url.empty() ? navigation_url_ : req_url;
    }
  } else if (method == "Network.loadingFailed") {
    if (!offline_ && !capture_ && !bundled_ && !decoration_ && !live_observed_emitted_) {
      const auto req_id = p.value("requestId", "");
      const auto key = session + "\n" + req_id;
      if (auto it = observed_in_flight_.find(key); it != observed_in_flight_.end()) {
        observed_in_flight_.erase(it);
        if (!p.value("canceled", false)) observed_incomplete_ = true;
        last_observed_at_ = std::chrono::steady_clock::now();
      }
    }
    if (session == session_ && p.value("type", "") == "Document" && !main_document_request_.empty() &&
        p.value("requestId", "") == main_document_request_ && !p.value("canceled", false)) {
      const auto error = p.value("errorText", "network error");
      // Only the work's own first load moves gateways; a page that later
      // navigates itself somewhere that fails has failed.
      if (initial_response_seen_ || !next_gateway(error)) fail("Artwork navigation failed: " + error);
    }
  } else if (method == "Network.responseReceived") {
    const auto& response = p.value("response", Json::object());
    if (!offline_ && !capture_ && !bundled_ && !decoration_ && !live_observed_emitted_) {
      const auto req_id = p.value("requestId", "");
      const auto key = session + "\n" + req_id;
      if (auto it = observed_in_flight_.find(key); it != observed_in_flight_.end()) {
        std::string obs_url = response.value("url", "");
        if (obs_url.empty()) obs_url = it->second.url;
        std::string obs_method = it->second.method;
        observed_in_flight_.erase(it);
        record_observed_resource(obs_url, obs_method, response.value("status", 0), "",
                                 response.value("mimeType", ""), response.value("headers", Json::object()));
      }
    }
    if (session != session_ || p.value("frameId", "") != main_frame_) return;
    const auto type = p.value("type", "");
    const bool main_document = type == "Document" && !main_document_request_.empty() &&
                               p.value("requestId", "") == main_document_request_;
    const bool initial_source = !initial_response_seen_ &&
                                response.value("url", "") == navigation_url_ &&
                                (main_document || type == "Media" || type == "Image");
    if (!main_document && !initial_source) return;
    // A script or meta refresh can navigate after the first successful load.
    // Validate each top-level response, but classify the original source once.
    const auto status = response.value("status", 0);
    if (status >= 400) {
      // A gateway's 4xx/5xx for a CID is that gateway's answer (a block, a
      // rate limit, a node that does not hold it), not the content's.
      if (initial_response_seen_ || !next_gateway("HTTP " + std::to_string(status), p.value("loaderId", "")))
        fail("Artwork HTTP " + std::to_string(status));
      return;
    }
    if (main_document && status >= 200 && status < 400) {
      std::string url = response.value("url", "");
      if (auto hash = url.find('#'); hash != std::string::npos) url = url.substr(0, hash);
      if (!hinted_request_.empty() && url == hinted_request_) url = unhinted_request_;
      if (!url.empty()) observed_entry_ = std::move(url);
    }
    if (!initial_source) return;
    initial_response_seen_ = true;
    auto mime = response.value("mimeType", "");
    Json classified = capture_ ? capture_->render_item(occurrence_.item) : occurrence_.item;
    classified["mimeType"] = mime;
    if (native_media(classified)) resolved_native_mime = mime;
    // A model served without an extension or an authored type is only known
    // here. The host restarts it in the bundled model renderer.
    else if (!bundled_ && !occurrence_.item.value("mimeType", "").starts_with("model/") && (mime.starts_with("model/gltf") || mime == "model/vnd.gltf.binary")) resolved_model_mime = mime;
  } else if (method == "Page.lifecycleEvent" && (!bundled_ || decoration_) && session == session_ &&
             p.value("name", "") == "load" && p.value("frameId", "") == main_frame_ &&
             !abandoned_loaders_.contains(p.value("loaderId", ""))) {
    if(document_url_.empty() || document_url_=="about:blank")return;
    loaded_ = true;
    if (routed_document_) {
      checking_bootstrap_ = true;
      send("Runtime.evaluate", {{"expression",
           "/\\bvar\\s+fxrand\\b/.test(document.querySelector('script#fxhash-snippet:not([src])')?.textContent || '') && "
           "typeof fxhash === 'undefined' && typeof fxrand === 'undefined'"},
           {"returnByValue", true}, {"throwOnSideEffect", true}, {"silent", true}, {"timeout", 250}},
           session_, [this, generation = document_generation_](const Json& result) {
             if (generation != document_generation_) return;
             checking_bootstrap_ = false;
             if (result.value("result", Json::object()).value("value", false) ||
                 (result.contains("exceptionDetails") && blocked_init_script_ && missing_init_binding_)) {
               // Filebase's `default-src 'self'` blocks fxhash's inline
               // bootstrap; another gateway serves the same edition intact.
               const std::string reason = blocked_init_script_
                   ? "Artwork bootstrap blocked by gateway Content-Security-Policy"
                   : "Artwork edition bootstrap did not initialize";
               if (!next_gateway(reason)) fail(reason);
             }
           });
    }
    loaded_at_=std::chrono::steady_clock::now();
    load_frame_ = frames.count;
    ff_browser_view_redraw(view_);
    if (!decoration_) playback_.committed(id);
    if (!bundled_) {
      check_sketch_startup_ = true;
      check_sketch_startup();
    }
  } else if (method == "Target.targetCrashed" || method == "Inspector.targetCrashed")
    fail("Public Chromium renderer crashed");

}
bool PublicBrowser::bundled_request(const Json& p, const std::string& session) {
  if (!bundled_) return false;
  auto url = p.at("request").value("url", "");
  if (!url.starts_with(bundle_prefix_)) return false;
  auto request = p.at("requestId");
  auto path = url.substr(bundle_prefix_.size());
  std::string data, mime = "application/octet-stream";
  if (session != session_) {
    send("Fetch.failRequest", {{"requestId", request}, {"errorReason", "AccessDenied"}}, session);
    return true;
  }
  if (path == "config.json") {
    const auto render_item = capture_ ? capture_->render_item(occurrence_.item) : occurrence_.item;
    Json config = {{"source", render_item.at("source")},
                   {"mime", render_item.value("mimeType", "")},
                   {"display", occurrence_.display},
                   {"displayRevision", occurrence_.display_revision},
                   {"paused", playback_.media_paused(id)}};
    config["display"]["background"] =
        display_color(occurrence_.display.value("background", "#000000"));
    data = config.dump();
    mime = "application/json";
  } else if (path.starts_with("events/")) {
    auto event = path.substr(7);
    if (event == "ready") {
      loaded_ = true;
      load_frame_ = frames.count;
      ff_browser_view_redraw(view_);
      if (!decoration_) playback_.committed(id);
    } else if (event.starts_with("configured/")) {
      auto revision = std::to_string(occurrence_.display_revision);
      if (event.substr(11) == revision && configured_revision_ != occurrence_.display_revision) {
        configured_revision_ = occurrence_.display_revision;
        configuration_frame_ = frames.count;
      }
    } else if (event == "error")
      fail("Bundled GLB renderer reported a loading or graphics error");
    data = "{}";
    mime = "application/json";
  } else {
    require(
        path.find("..") == std::string::npos && path.find_first_of("?%#\\") == std::string::npos,
        "bundle_resource", "Invalid bundled resource path");
    auto root = std::filesystem::canonical(resources_);
    auto file = std::filesystem::canonical(root / path);
    require(file.string().starts_with(root.string() + "/"), "bundle_resource",
            "Bundled resource outside root");
    require(std::filesystem::file_size(file) <= 32 * 1024 * 1024, "bundle_resource",
            "Bundled resource exceeds limit");
    std::ifstream input(file, std::ios::binary);
    data.assign(std::istreambuf_iterator<char>(input), {});
    require(bool(input) || input.eof(), "bundle_resource", "Cannot read bundled resource");
    if (path.ends_with(".js"))
      mime = "text/javascript";
    else if (path.ends_with(".html"))
      mime = "text/html";
    else if (path.ends_with(".wasm"))
      mime = "application/wasm";
  }
  send("Fetch.fulfillRequest",
       {{"requestId", request},
        {"responseCode", 200},
        {"responseHeaders", Json::array({{{"name", "Content-Type"}, {"value", mime}},
                                         {{"name", "Cache-Control"}, {"value", "no-store"}}})},
        {"body", base64(data)}},
       session);
  return true;
}
void PublicBrowser::poll() {
  if (failed_) return;
  try {
    for (int count = 0; count < 64 && !writes_.empty(); ++count) {
      auto& pending = writes_.front();
      auto n = write(writer_, pending.data.data() + pending.offset,
                     pending.data.size() - pending.offset);
      if (n < 0 && (errno == EAGAIN || errno == EINTR)) break;
      require(n > 0, "browser_exit", "Engine command pipe closed");
      pending.offset += n;
      if (pending.offset == pending.data.size()) {
        if (pending.health_probe) health_.written(std::chrono::steady_clock::now());
        queued_bytes_ -= pending.data.size();
        writes_.pop_front();
      }
    }
    char block[65536];
    for (int count = 0; count < 16; ++count) {
      auto n = read(reader_, block, sizeof(block));
      if (n < 0 && (errno == EAGAIN || errno == EINTR)) break;
      require(n > 0, "browser_exit", "Public Chromium event pipe closed");
      buffer_.append(block, n);
      require(buffer_.size() < 48 * 1024 * 1024, "browser_limit", "Engine message exceeds 48 MiB");
    }
    for (int count = 0; count < 128; ++count) {
      auto end = buffer_.find('\0');
      if (end == std::string::npos) break;
      auto value = Json::parse(buffer_.substr(0, end));
      buffer_.erase(0, end + 1);
      message(value);
    }
    const auto probe = health_.poll(std::chrono::steady_clock::now(), loaded_);
    if (!offline_ && !capture_ && !bundled_ && !decoration_ && loaded_ && !live_observed_emitted_ &&
        (!observed_resources_.empty() || observed_incomplete_)) {
      const auto now = std::chrono::steady_clock::now();
      const auto quiet = last_observed_at_ > loaded_at_ ? now - last_observed_at_ : now - loaded_at_;
      const bool quiet_ready = observed_in_flight_.empty() && quiet >= std::chrono::seconds(3);
      const bool deadline_reached = now - loaded_at_ >= std::chrono::seconds(15);
      if (quiet_ready || deadline_reached) {
        if (!observed_in_flight_.empty()) observed_incomplete_ = true;
        live_observed_emitted_ = true;
        observed_in_flight_.clear();
        std::string observed_entry = observed_entry_;
        if (observed_entry.empty()) {
          observed_entry = navigation_url_;
          if (auto hash = observed_entry.find('#'); hash != std::string::npos)
            observed_entry = observed_entry.substr(0, hash);
          if (!hinted_request_.empty() && observed_entry == hinted_request_)
            observed_entry = unhinted_request_;
        }
        playback_.live_observed(id, occurrence_.item.at("source").get<std::string>(),
                                observed_resources_, observed_incomplete_, observed_entry);
      }
    }
    require(probe != CefHealthProbe::Action::write_timeout, "browser_backpressure",
            "Could not write the artwork layout health probe while polling the DevTools pipe");
    require(probe != CefHealthProbe::Action::reply_timeout, "renderer_unresponsive",
            "Artwork renderer did not answer its layout health probe during 5 seconds of polling");
    if (probe == CefHealthProbe::Action::send)
      send("Page.getLayoutMetrics", Json::object(), session_, [this](const Json&) {
        health_.answered();
        check_sketch_startup();
      });
    // Only materialize one archived response at a time. A 32 MiB range
    // expands to almost 43 MiB on the pipe; drain it before admitting the
    // next response so parallel fetches cannot exhaust the output budget.
    if (!cache_reading_ && !cache_queue_.empty() && queued_bytes_ < 1024 * 1024) {
      auto& next = cache_queue_.front();
      if (cache_request(cache_, bundle_root_, next.session, next.request, next.query, false, false, capture_)) {
        cache_reading_ = true;
      } else if (!continue_mixed_request(next.session, next.request)) {
        send("Fetch.failRequest", {{"requestId", next.request}, {"errorReason", "InsufficientResources"}}, next.session);
      }
      cache_queue_.pop_front();
    }
    auto cached = queued_bytes_ < 1024 * 1024 ? cache_->take() : std::deque<CacheReply>{};
    for (auto& reply : cached) {
      cache_reading_ = false;
      const auto mixed_key = reply.session + "\n" + reply.request;
      if (reply.error.empty() && reply.metadata.contains("nativeMime") &&
          reply.session == session_ && !bundled_) {
        Json classified = capture_ ? capture_->render_item(occurrence_.item) : occurrence_.item;
        classified["mimeType"] = reply.metadata.at("nativeMime");
        require(native_media(classified), "cache_protocol", "Invalid native media handoff");
        resolved_native_mime = reply.metadata.at("nativeMime");
        // The host replaces this browser with a network-isolated native worker.
        // Legacy response bytes/headers never execute in an artist document.
        continue;
      }
      if (reply.metadata.contains("streamHash")) {
        const auto url = reply.metadata.at("url").get<std::string>();
        if (streams_.contains(url) && streams_.at(url).at("hash") == reply.metadata.at("streamHash")) {
          mixed_requests_.erase(mixed_key);
          ++cache_hits_;
          send("Fetch.continueRequest", {{"requestId", reply.request}}, reply.session);
          continue;
        }
        reply.error = "Capture changed while the browser was running";
      }
      if (!reply.error.empty() && continue_mixed_request(reply.session, reply.request)) continue;
      mixed_requests_.erase(mixed_key);
      if (!reply.error.empty()) {
        ++cache_misses_;
        playback_.runtime_notice(id,
                                 "A captured resource or live service was unavailable. Playback "
                                 "may be incomplete; runtime status records the cache misses.");
        send("Fetch.failRequest",
             {{"requestId", reply.request}, {"errorReason", "InternetDisconnected"}},
             reply.session);
      } else {
        ++cache_hits_;
        cache_coverage_ = reply.metadata.value("complete", false);
        // Locally replayed bytes already have an owner. Only live HTTP
        // responses should populate the browser's disposable artwork cache.
        auto headers = reply.metadata.at("headers");
        headers.push_back({{"name", "Cache-Control"}, {"value", "no-store"}});
        send("Fetch.fulfillRequest",
             {{"requestId", reply.request},
              {"responseCode", reply.metadata.at("status")},
              {"responseHeaders", headers},
              {"body", base64(reply.body)}},
             reply.session);
      }
    }
    playback_.media_status(
        id, {{"backend", "cef-views"},
             {"browserPid", pid_},
             {"documentUrl", document_url_},
             {"inlineScriptBlocked", blocked_init_script_}, {"startupReferenceError", missing_init_binding_},
             {"nestedCompositorGpuPasses", compositor_gpu_passes_},
             {"exportedFrames", frames.count},
             {"offline", offline_},
             {"videoDecode", software_video_ ? "software" : "hardware"},
             {"cacheHits", cache_hits_},
             {"cacheMisses", cache_misses_},
             {"captureCoverageComplete", cache_coverage_ && unsupported_worker_targets_ == 0},
             {"unsupportedWorkerTargets", unsupported_worker_targets_}});
    require(navigation_error_.empty() || !resolved_native_mime.empty() || !resolved_model_mime.empty(), "browser_navigation",
            navigation_error_);
    while (!submissions_.empty()) {
      const auto& frame = submissions_.front();
      const auto sample = presentation_.outcome(frame.host_serial);
      const auto elapsed = std::chrono::steady_clock::now() - frame.submitted;
      const bool confirmed = sample.serial && (!sample.timestamp_ns || sample.clock == CLOCK_MONOTONIC);
      if (!confirmed && elapsed < std::chrono::milliseconds(500)) break;
      // Only a matching presentation gets a timestamp. Explicit discard and
      // timeout both release this commit without reporting fictitious scanout.
      ff_browser_view_complete(view_, frame.nested_commit, confirmed ? sample.timestamp_ns : 0,
                               sample.refresh_ns, sample.flags);
      presentation_.browser_feedback(std::chrono::duration<double, std::milli>(elapsed).count(),
                                     !confirmed);
      submissions_.pop_front();
    }
    ff_browser_server_poll(server_);
    // The blit and the final draw use the same GL context. Their GPU command
    // order is sufficient for display. Only producer reuse needs a CPU-side
    // fence check. The fence moves with its texture when FramePair swaps.
    const bool source_released = presentation_.copy_ready(frames.shown) &&
                                 presentation_.copy_ready(frames.capture);
    // After a swap the old shown buffer becomes the spare. Release its lock as
    // soon as the last GPU read completes, even while the producer is idle.
    const bool writable = presentation_.import_read_complete(frames.capture);
    if (!frames.pending && writable && frames.capture.producer_buffer)
      presentation_.destroy(frames.capture);
    if (writable && source_released && submissions_.size() < max_submissions_ &&
        (!frames.pending || !loaded_ || frames.count <= load_frame_ ||
         frames.capture.display_revision != occurrence_.display_revision)) {
      ff_browser_frame frame{};
      auto result = ff_browser_view_frame(view_, &frame);
      require(result >= 0, "browser_acceleration",
              "Public engine requires accelerated DMA-BUF surfaces");
      if (result > 0) {
        require(frame.count > 0 && frame.count <= 4, "browser_acceleration",
                "Invalid browser DMA plane count");
        compositor_gpu_passes_ += frame.compositor_copies;
        DmaFrame dma{};
        dma.width = frame.width;
        dma.height = frame.height;
        dma.count = frame.count;
        dma.format = frame.format;
        dma.modifier = frame.modifier;
        for (int i = 0; i < frame.count; ++i)
          dma.planes[i] = {frame.fd[i], frame.stride[i], frame.offset[i]};
        // An explicit wlroots lock keeps the DMA-BUF valid through later UI
        // draws. Non-RGB exports use the existing fenced blit fallback.
        if (frames.pending) presentation_.coalesced_frame();
        frames.pending = false;
        std::shared_ptr<void> producer(ff_browser_view_lock_frame(view_), ff_browser_frame_unlock);
        // Chromium 158 drops embedded 4K H.264 frames when its buffers stay
        // locked through display. The fenced blit releases them sooner. CEF
        // Views 156 sustained the same clip with direct RGB sampling on FF1.
        presentation_.accelerated(frames.capture, dma, std::move(producer), true);
        ff_browser_view_frame_requested(view_);
        auto b = presentation_.bounds(occurrence_.display);
        frames.capture.display_revision =
            frame.layout_ready && frame.width == b.width && frame.height == b.height &&
                    (!bundled_ || decoration_ ||
                     (configured_revision_ == occurrence_.display_revision &&
                      frames.count + 1 > configuration_frame_))
                ? occurrence_.display_revision
                : 0;
        frames.captured();
        if (!loaded_ || frames.count <= load_frame_ || !frames.capture.display_revision) ff_browser_view_presented(view_);
      }
    }
    int status;
    auto exit = waitpid(pid_, &status, WNOHANG);
    if (exit == pid_) {
      pid_ = -1;
      retire_browser_profile(profile_);
      throw Error("browser_exit", "Public Chromium exited: " + std::to_string(status));
    }
    require(loaded_ || std::chrono::steady_clock::now() - started_ < std::chrono::seconds(30),
            "browser_timeout", "Artwork did not complete navigation within 30 seconds");
    update();
  } catch (const std::exception& error) {
    fail(error.what());
  }
}
bool PublicBrowser::has_ready_frame() const {
  if (checking_bootstrap_) return false;
  return !failed_ && resolved_native_mime.empty() && resolved_model_mime.empty() && loaded_ && frames.count > load_frame_ &&
         frames.latest().display_revision == occurrence_.display_revision;
}
void PublicBrowser::did_present() {
  if (!frames.pending) return;
  frames.submitted();
  if (decoration_ || !presentation_.frame_serial()) {
    ff_browser_view_presented(view_);
    return;
  }
  if (auto commit = ff_browser_view_take_commit(view_))
    submissions_.push_back({presentation_.swap_serial(), commit, std::chrono::steady_clock::now()});
}
void PublicBrowser::apply_page_background() {
  const auto stage = display_color(occurrence_.display.value("background", "#000000"));
  if (stage == page_background_) return;
  page_background_ = stage;
  const auto channel = [&](size_t at) { return std::stoi(stage.substr(at, 2), nullptr, 16); };
  send("Emulation.setDefaultBackgroundColorOverride",
       {{"color", {{"r", channel(1)}, {"g", channel(3)}, {"b", channel(5)}, {"a", 1}}}}, session_);
}

void PublicBrowser::update() {
  const auto previous_revision=occurrence_.display_revision;
  const auto old_bounds=presentation_.bounds(occurrence_.display);
  if (playback_.desired() && playback_.desired()->id == id) {
    occurrence_.display = playback_.desired()->display;
    occurrence_.display_revision = playback_.desired()->display_revision;
  } else if (playback_.visible() && playback_.visible()->id == id) {
    occurrence_.display = playback_.visible()->display;
    occurrence_.display_revision = playback_.visible()->display_revision;
  }
  // A background change (preview or saved) reaches the page's default
  // colour too, or its unpainted areas keep the old one beside the new stage.
  if (!bundled_ && !session_.empty()) apply_page_background();
  // The work was told fit or crop in its URL. ff-player rebuilt the iframe URL
  // when the setting changed; restart the occurrence to do the same.
  if (hinted_fill_ && *hinted_fill_ != (occurrence_.display.value("scaling", "fit") == "fill")) hint_stale_ = true;
  auto b = presentation_.bounds(occurrence_.display);
  // Some CEF Views builds retain the old fullscreen buffer indefinitely.
  // If no reflow reaches composition, reopen at the requested dimensions.
  // A fresh worker begins with those dimensions and does not arm this timer.
  if(b.width!=old_bounds.width || b.height!=old_bounds.height)
    resize_started_at_=std::chrono::steady_clock::now();
  const auto& composed=playback_.composition();
  if(resize_started_at_ && composed.is_object() && composed.value("occurrence","")==id &&
     composed.value("displayRevision",uint64_t(0))==occurrence_.display_revision)
    resize_started_at_.reset();
  ff_browser_view_resize(view_, b.width, b.height);
  if(previous_revision!=occurrence_.display_revision &&
     b.width==old_bounds.width && b.height==old_bounds.height)ff_browser_view_redraw(view_);
}
void PublicBrowser::input(const Json& p) {
  if (failed_) return;
  auto kind = p.value("kind", "");
  if (kind == "blur") {
    ff_browser_view_blur(view_);
    return;
  }
  ff_browser_view_modifiers(view_, p.value("shift", false), p.value("control", false),
                            p.value("alt", false), p.value("meta", false));
  if (kind == "move" || kind == "button")
    ff_browser_view_pointer(view_, p.value("x", 0), p.value("y", 0));
  if (kind == "button") {
    auto b = p.value("button", 1);
    ff_browser_view_button(view_,
                           b == 1   ? BTN_LEFT
                           : b == 2 ? BTN_MIDDLE
                                    : BTN_RIGHT,
                           p.value("down", false));
  } else if (kind == "wheel")
    // Chromium converts Wayland axis units to 12 CSS pixels. The protocol
    // retains CSS-pixel deltas, matching the previous phone input adapter.
    ff_browser_view_wheel(view_, -p.value("dx", 0) / 12.0, -p.value("dy", 0) / 12.0);
  else if (kind == "key" && !session_.empty()) {
    // Wayland key presses synthesize printable text. The player protocol keeps
    // raw physical keys separate, matching the phone's raw+text sequence.
    ff_browser_view_focus(view_);
    send("Input.dispatchKeyEvent", browser_key(p), session_);
  } else if (kind == "text" && !session_.empty()) {
    ff_browser_view_focus(view_);
    auto text = p.at("text").get<std::string>();
    if (text == "\n" || text == "\r")
      send("Input.dispatchKeyEvent",
           {{"type", "char"},
            {"key", "Enter"},
            {"windowsVirtualKeyCode", 13},
            {"text", "\r"},
            {"unmodifiedText", "\r"}},
           session_);
    else if (text.size() == 1 && uint8_t(text[0]) >= 32 && uint8_t(text[0]) < 127)
      send("Input.dispatchKeyEvent", {{"type", "char"}, {"text", text}, {"unmodifiedText", text}},
           session_);
    else
      send("Input.insertText", {{"text", text}}, session_);
  }
}
}  // namespace ff
