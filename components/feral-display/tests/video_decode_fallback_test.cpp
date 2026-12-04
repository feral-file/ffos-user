#include "ff/video_decode_fallback.hpp"
#include <filesystem>
#include <fstream>
#include <stdexcept>

namespace {
void check(bool value, const char* reason) {
  if (!value) throw std::runtime_error(reason);
}
}  // namespace

int main() {
  // The GPU copy failure as Chromium 156 forwards it to the console.
  check(ff::webgl_video_upload_failed(
            {{"source", "rendering"},
             {"level", "warning"},
             {"text", "[.WebGL-0x56271bce2580]GL_INVALID_VALUE: glCopySubTextureCHROMIUM: Source texture is not a valid "
                      "texture object."}}),
        "The failed video upload is recognised");
  check(!ff::webgl_video_upload_failed({{"source", "javascript"},
                                        {"text", "glCopySubTextureCHROMIUM: Source texture is not a valid texture object"}}),
        "A page cannot trigger the fallback with console.log");
  check(!ff::webgl_video_upload_failed({{"source", "rendering"}, {"text", "WebGL: INVALID_OPERATION: drawArrays"}}),
        "Other WebGL errors are ignored");
  check(!ff::webgl_video_upload_failed(nullptr), "A malformed entry is ignored");

  auto directory = std::filesystem::temp_directory_path() / ("ff-video-decode-" + ff::uuid());
  std::filesystem::create_directories(directory);
  const auto path = (directory / "software-video-decode.json").string();
  {
    ff::SoftwareVideoWorks works(path);
    check(!works.contains("https://example.org/work"), "A missing file is an empty set");
    works.add("https://example.org/work");
    works.add("https://example.org/work");
    check(works.contains("https://example.org/work"), "An added work is remembered");
    check(!works.contains("https://example.org/other"), "Other works keep hardware decoding");
  }
  {
    ff::SoftwareVideoWorks works(path);
    check(works.contains("https://example.org/work"), "The set survives a restart");
    std::ifstream file(path);
    auto saved = ff::Json::parse(file);
    check(saved.size() == 1 && saved[0].get<std::string>().find("example.org") == std::string::npos,
          "Only digests are stored, once each");
  }
  {
    ff::SoftwareVideoWorks works(path);
    for (size_t i = 0; i < ff::SoftwareVideoWorks::limit; ++i) works.add("https://example.org/" + std::to_string(i));
    check(!works.contains("https://example.org/work"), "The oldest work is dropped beyond the limit");
    check(works.contains("https://example.org/0") && works.contains("https://example.org/511"),
          "Newer works are kept");
  }
  {
    std::ofstream(path, std::ios::trunc) << "{not json";
    ff::SoftwareVideoWorks works(path);
    check(!works.contains("https://example.org/0"), "A corrupt file is an empty set");
    works.add("https://example.org/again");
    check(ff::SoftwareVideoWorks(path).contains("https://example.org/again"), "A corrupt file is replaced");
  }
  std::filesystem::remove_all(directory);
}
