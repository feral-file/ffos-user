#include <json.hpp>
#include "ff/cache_path.hpp"
#include "ff/gamepads.hpp"
#include <fstream>
#include <set>
#include <fcntl.h>
#include <sys/file.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <unistd.h>
#include <algorithm>
#include <cerrno>
#include <ctime>
#include <filesystem>
#include <iostream>
#include <stdexcept>
#include <string>
#include <vector>

namespace {
namespace fs = std::filesystem;
using Args = std::vector<std::string>;

void append(Args& args, std::initializer_list<std::string> values) {
  args.insert(args.end(), values);
}
std::string env(const char* key) {
  const char* value = getenv(key);
  if (!value || !*value) throw std::runtime_error(std::string("missing ") + key);
  return value;
}
int execute(Args& args) {
  std::vector<char*> argv;
  for (auto& arg : args) argv.push_back(arg.data());
  argv.push_back(nullptr);
  execv(argv[0], argv.data());
  perror(argv[0]);
  return 1;
}
void bind_read_only(Args& args, const fs::path& path) {
  append(args, {"--ro-bind", path.string(), path.string()});
}

// The parent retains a lease while bwrap and the broker repurpose inherited FDs.
int browser_cache(Args& mounts, Args& flags, const std::string& key,
                  const char* max_bytes, const char* max_days) {
  const auto root = ff::artwork_cache_root();
  const auto entry = ff::cache_entry(key);
  if (root.empty() || entry.empty()) return -1;
  const auto epoch = ff::cache_epoch(root);
  if (!epoch || entry.parent_path() != (epoch->empty() ? fs::path{} : fs::path("epoch-" + *epoch))) return -1;
  const auto dir = root / entry;
  std::error_code ec;
  fs::create_directories(dir, ec);
  if (ec) return -1;
  int fd = open(dir.c_str(), O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
  if (fd < 0) return -1;
  struct stat inode{}, current{};
  if (flock(fd, LOCK_EX | LOCK_NB) || fstat(fd, &inode) || lstat(dir.c_str(), &current) ||
      current.st_dev != inode.st_dev || current.st_ino != inode.st_ino ||
      time(nullptr) - inode.st_mtime >= std::stoll(max_days) * 86400 || futimens(fd, nullptr)) {
    close(fd);
    return -1;
  }
  append(mounts, {"--bind", dir.string(), "/artwork-cache"});
  append(flags, {"--disk-cache-dir=/artwork-cache",
                 "--disk-cache-size=" + std::to_string(std::min(67108864LL, std::stoll(max_bytes)))});
  return fd;
}
}

int launch_sandbox(int argc, char** argv) {
  try {
    const std::string self = fs::canonical("/proc/self/exe");
    const fs::path root = fs::path(self).parent_path();
    bool browser = std::string_view(argv[1]) == "--launch-browser";
    if ((browser && argc != 12) || (!browser && argc != 3)) return 2;
    const std::string_view video = browser ? argv[11] : "";
    if (browser && video != "hardware-video" && video != "software-video") return 2;
    bool online = browser ? std::string_view(argv[3]) == "online" : std::string_view(argv[2]) != "--offline";
    bool lan = browser ? std::string_view(argv[5]) == "lan" : std::string_view(argv[2]) == "--lan";
    Args args;
    if (online) append(args, {self, lan ? "host-lan" : "host"});
    append(args, {"/usr/bin/bwrap", "--die-with-parent", "--new-session", "--unshare-all", "--clearenv",
                  "--ro-bind", "/usr", "/usr", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib", "/lib64",
                  "--proc", "/proc", "--dev", "/dev", "--dev-bind", "/dev/dri", "/dev/dri", "--tmpfs", "/tmp"});
    if (!root.string().starts_with("/usr/")) bind_read_only(args, root);
    for (const char* path : {"/sys/devices", "/sys/dev/char", "/sys/class/drm", "/etc/ssl", "/etc/fonts",
                             "/etc/resolv.conf", "/etc/hosts", "/etc/ca-certificates"})
      if (fs::exists(path)) bind_read_only(args, path);
    append(args, {"--setenv", "LANG", "C.UTF-8"});
    Args child;
    if (online) append(child, {self, "inside"});
    int lease = -1;
    if (browser) {
      append(args, {"--bind", argv[2], "/profile", "--setenv", "AMD_DEBUG", "nodcc"});
      // Gamepads connected when the work starts, and nothing else from
      // /dev/input: only the nodes and udev records ff::gamepad_nodes admits.
      // A pad connected later is seen by the next work.
      auto pads = ff::gamepad_nodes("/sys/class/input", "/run/udev/data", "/dev/input");
      for (const auto& pad : pads) {
        append(args, {"--dev-bind", pad.node.string(), pad.node.string()});
        bind_read_only(args, pad.record);
      }
      if (!pads.empty()) bind_read_only(args, "/sys/class/input");
      // Web works play sound through the session's PulseAudio server, like
      // the media worker below. The socket is the only path into the runtime
      // directory; capture stays denied by the browser's permission policy.
      // A session without audio still shows the work, so nothing here throws.
      const char* runtime = getenv("XDG_RUNTIME_DIR");
      const auto pulse = fs::path(runtime ? runtime : "") / "pulse/native";
      std::error_code no_audio;
      if (runtime && *runtime && fs::is_socket(pulse, no_audio)) {
        bind_read_only(args, pulse);
        append(args, {"--setenv", "PULSE_SERVER", "unix:" + pulse.string()});
      }
      // Works that draw a clock read the device's zone. Recreate the symlink
      // rather than binding the file: Chromium names the zone from the link
      // target, and /usr/share/zoneinfo is already visible.
      std::error_code no_zone;
      auto zone = fs::read_symlink("/etc/localtime", no_zone);
      if (!no_zone) {
        zone = (fs::path("/etc") / zone).lexically_normal();
        if (zone.string().starts_with("/usr/share/zoneinfo/"))
          append(args, {"--symlink", zone.string(), "/etc/localtime"});
      }
      auto index = fs::path(argv[2]) / "stream-index.json";
      if (fs::exists(index)) {
        // Each mount holds one immutable captured object. The store, other
        // artworks and the index's original writable name stay outside /streams.
        auto resources = nlohmann::json::parse(std::ifstream(index));
        std::set<std::string> mounted;
        append(args, {"--ro-bind", index.string(), "/streams/index.json",
                      "--ro-bind", index.string(), "/profile/stream-index.json"});
        for (const auto& resource : resources) {
          auto hash = resource.at("hash").get<std::string>();
          if (hash.size()!=64 || hash.find_first_not_of("0123456789abcdef")!=hash.npos) return 2;
          if (mounted.insert(hash).second)
            append(args, {"--ro-bind", (fs::path(argv[10]) / "blobs" / hash).string(), "/streams/" + hash});
        }
      }
      append(args, {"--setenv", "WAYLAND_DISPLAY", "/profile/wayland"});
      append(child, {self, "--cef", "--ozone-platform=wayland", "--kiosk", "--no-first-run",
                     "--no-default-browser-check", "--disable-extensions", "--disable-background-networking",
                     "--disable-dev-shm-usage", "--deny-permission-prompts", "--test-type=gpu", "--enable-gpu",
                     "--enable-unsafe-webgpu", "--use-angle=vulkan", "--disable-vulkan-surface",
                     "--enable-features=Vulkan,VulkanFromANGLE,DefaultANGLEVulkan,VaapiIgnoreDriverChecks",
                     "--user-data-dir=/profile", "--remote-debugging-pipe",
                     // A work a few pixels larger than the screen must not grow scrollbars.
                     "--hide-scrollbars"});
      // A work whose <video> frames WebGL could not read on this GPU decodes in
      // software; every other work keeps VA-API (video_decode_fallback.hpp).
      if (video == "software-video") child.push_back("--disable-accelerated-video-decode");
      if (std::string_view(argv[4]) == "debug") append(child, {"--remote-debugging-port=0", "--remote-debugging-address=127.0.0.1"});
      if (online) append(child, {"--proxy-server=http://127.0.0.1:17873", "--proxy-bypass-list=<-loopback>"});
      child.push_back(std::string_view(argv[6]) == "auto" ? "--autoplay-policy=no-user-gesture-required"
                                                          : "--autoplay-policy=user-gesture-required");
      lease = browser_cache(args, child, argv[7], argv[8], argv[9]);
      child.push_back("about:blank");
    } else {
      const auto runtime = env("XDG_RUNTIME_DIR");
      const std::string display = getenv("WAYLAND_DISPLAY") ? getenv("WAYLAND_DISPLAY") : "wayland-0";
      if (display.empty() || display.front() == '.' || display.find('/') != display.npos) return 2;
      bind_read_only(args, fs::path(runtime) / display);
      auto pulse = fs::path(runtime) / "pulse/native";
      if (fs::is_socket(pulse)) {
        bind_read_only(args, pulse);
        append(args, {"--setenv", "PULSE_SERVER", "unix:" + pulse.string()});
      }
      append(args, {"--setenv", "XDG_RUNTIME_DIR", runtime, "--setenv", "WAYLAND_DISPLAY", display,
                    "--setenv", "SDL_VIDEODRIVER", "wayland", "--setenv", "SDL_VIDEO_WAYLAND_ALLOW_LIBDECOR", "0",
                    "--setenv", "LD_LIBRARY_PATH", (root / "media").string(), "--setenv", "MALLOC_ARENA_MAX", "2",
                    "--setenv", "HOME", "/tmp"});
      // libmpv uses libcurl, which selects its proxy by URL scheme.
      if (online) append(args, {"--setenv", "http_proxy", "http://127.0.0.1:17873",
                                "--setenv", "https_proxy", "http://127.0.0.1:17873"});
      append(child, {self, "--decode"});
    }
    args.insert(args.end(), child.begin(), child.end());
    if (lease < 0) return execute(args);
    pid_t pid = fork();
    if (pid == 0) { close(lease); _exit(execute(args)); }
    int status = 0;
    pid_t result = -1;
    if (pid > 0) do { result = waitpid(pid, &status, 0); } while (result < 0 && errno == EINTR);
    close(lease);
    return result > 0 && WIFEXITED(status) ? WEXITSTATUS(status) : 1;
  } catch (const std::exception& error) {
    std::cerr << "Artwork sandbox: " << error.what() << '\n';
    return 1;
  }
}
