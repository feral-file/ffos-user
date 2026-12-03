#pragma once

#include <fcntl.h>
#include <sys/stat.h>
#include <unistd.h>

#include <cerrno>
#include <cstdlib>
#include <filesystem>
#include <optional>
#include <string>
#include <string_view>

namespace ff {
inline bool cache_hash(std::string_view value) {
  return value.size() == 64 && value.find_first_not_of("0123456789abcdef") == value.npos;
}

inline std::filesystem::path artwork_cache_root() {
  const char* home = std::getenv("HOME");
  return home && *home ? std::filesystem::path(home) / ".cache/player-artworks" : std::filesystem::path{};
}

// An absent marker selects the existing layout. An unreadable or damaged
// marker disables caching until a subsequent successful clear.
inline std::optional<std::string> cache_epoch(const std::filesystem::path& root) {
  int fd = open((root / "current").c_str(), O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
  if (fd < 0) {
    if (errno == ENOENT) return "";
    return std::nullopt;
  }
  struct stat info{};
  std::string epoch(64, '\0');
  const bool valid = fstat(fd, &info) == 0 && S_ISREG(info.st_mode) && info.st_size == 64 &&
                     read(fd, epoch.data(), epoch.size()) == 64 && cache_hash(epoch);
  close(fd);
  if (!valid) return std::nullopt;
  return epoch;
}

inline std::filesystem::path cache_entry(std::string_view key) {
  const auto split = key.find('/');
  if (split == key.npos) return cache_hash(key) ? std::filesystem::path(key) : std::filesystem::path{};
  const auto epoch = key.substr(0, split);
  const auto entry = key.substr(split + 1);
  return cache_hash(epoch) && cache_hash(entry) ? std::filesystem::path("epoch-" + std::string(epoch)) / entry
                                               : std::filesystem::path{};
}
}  // namespace ff
