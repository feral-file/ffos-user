#pragma once
// Web works whose <video> frames cannot reach WebGL on FF1.
//
// FF1 runs Chromium with ANGLE on Vulkan and forces VA-API decoding on its
// AMD GPU (VaapiIgnoreDriverChecks; upstream gates AMD on Vulkan as untested).
// VA-API frames are multiplanar NV12 shared images that prefer an external
// sampler. WebGL's texImage2D(video) then picks a direct GL copy, which the
// ANGLE-Vulkan backing refuses (angle_vulkan_image_backing.cc, Chromium 156):
// every upload fails inside the GPU process, the WebGL texture stays empty and
// the work fades to black. Nothing reports the failure to the page, so the
// work never falls back on its own. Plain <video> playback is unaffected.
//
// webgl_video_upload.hpp stages common RGBA uploads before this can happen.
// Keep recovery for other upload paths and unavailable canvas contexts.
// Software-decoded frames are plain CPU frames that WebGL uploads through a
// single-plane RGBA intermediate, which works. Hardware decoding stays the
// default because embedded 4K H.264 and HEVC need it (HOMELAB-PARITY.md).
// A work that hits the failure once is remembered here and every later launch
// of it decodes in software: it goes black at most once per device.
#include "ff/json.hpp"
#include "ff/sha256.hpp"
#include <algorithm>
#include <cstdio>
#include <fstream>
#include <string>
#include <vector>

namespace ff {

// Chromium forwards GPU-side GL errors to the page console as `rendering`
// warnings (WebGLRenderingContextBase::OnErrorMessage, up to 256 per
// context). This is the copy that fails for every frame of the upload.
inline bool webgl_video_upload_failed(const Json& entry) {
  if (!entry.is_object() || entry.value("source", "") != "rendering") return false;
  return entry.value("text", "").find("glCopySubTextureCHROMIUM: Source texture is not a valid texture object") !=
         std::string::npos;
}

// Persistent, bounded set of works (by source digest) that must decode video
// in software. A corrupt or missing file is an empty set: the cost of losing
// it is one more black start per affected work, never a failed launch.
class SoftwareVideoWorks {
 public:
  static constexpr size_t limit = 512;
  explicit SoftwareVideoWorks(std::string path) : path_(std::move(path)) {
    try {
      std::ifstream file(path_);
      if (!file) return;
      auto saved = Json::parse(file);
      if (!saved.is_array()) return;
      for (const auto& digest : saved)
        if (digest.is_string() && digest.get<std::string>().size() == 64) digests_.push_back(digest);
      if (digests_.size() > limit) digests_.erase(digests_.begin(), digests_.end() - limit);
    } catch (...) {
      digests_.clear();
    }
  }
  bool contains(const std::string& source) const {
    return std::find(digests_.begin(), digests_.end(), sha256_hex(source)) != digests_.end();
  }
  // Newest last; the oldest entry is dropped beyond the limit. Written through
  // a temporary file so a power loss cannot leave a truncated set.
  void add(const std::string& source) {
    auto digest = sha256_hex(source);
    if (std::find(digests_.begin(), digests_.end(), digest) != digests_.end()) return;
    digests_.push_back(std::move(digest));
    if (digests_.size() > limit) digests_.erase(digests_.begin());
    const auto temporary = path_ + ".tmp";
    {
      std::ofstream file(temporary, std::ios::trunc);
      file << Json(digests_).dump();
      if (!file.flush()) return;  // Memory still holds it for this session.
    }
    std::rename(temporary.c_str(), path_.c_str());
  }

 private:
  std::string path_;
  std::vector<std::string> digests_;
};

}  // namespace ff
