#pragma once
#include "ff/artwork_fade.hpp"
#include "ff/playback.hpp"
#include <cstdint>
#include <string>
#include <vector>

namespace ff {
// Device UI is rasterized only when content/geometry changes. Artwork never
// passes through Cairo.
struct UIRaster {
  int width = 0, height = 0;
  std::vector<uint8_t> rgba;
};
struct PointerRaster {
  UIRaster image;
  int hotspot;
};
PointerRaster render_pointer(int size, bool pressed);
void load_device_fonts(const std::string& directory);
UIRaster render_panel(const Json& overlay, int width, int height);
UIRaster render_loading_label();
UIRaster render_message(const std::string& text, int width, int height, bool full = true);
bool has_tombstone(const Occurrence& occurrence);
UIRaster render_title_card(const Occurrence& occurrence, int width, int height);

// 3.1.0 RENDER_LOADING_DELAY_MS: a selected work with no frame to present
// after this long gets the full-stage black "Loading..." cover, over the
// previous work when one is still on screen.
inline constexpr uint64_t loading_cover_delay_ms = 2000;
inline bool awaiting_frame(const Occurrence& selected) {
  return (selected.stage == "loading" || selected.stage == "committed") && !selected.frame_available;
}

// 3.1.0 ExhibitionCard: `transition: opacity 900ms ease`, in and out. `from`
// is the opacity on screen when the card last changed direction, so a card
// that is hidden mid-fade leaves from where it was instead of jumping.
inline float title_card_opacity(float from, bool shown, uint64_t elapsed_ms) {
  const float target = shown ? 1.f : 0.f;
  const float eased = artwork_ease(elapsed_ms / 900.0);
  return eased >= 1 ? target : from + (target - from) * eased;
}

class TitleCardClock {
 public:
  void select(const std::string& playlist, uint64_t now);
  const std::optional<Occurrence>& artwork(uint64_t now, const std::optional<Occurrence>& selected,
                                          const std::optional<Occurrence>& presented) const;
  // Whether the card is owed the screen. Its pixels follow opacity(), which
  // eases in from this turning true and out for 900 ms after it turns false.
  bool visible(uint64_t now, bool titled, bool work_ready, bool can_show=true);
  float opacity(uint64_t now) const { return title_card_opacity(fade_from_, shown_, now - fade_at_); }
 private:
  bool covering(uint64_t now, bool titled, bool work_ready, bool can_show);
  static constexpr uint64_t hour_ms = 3600000;
  std::string playlist_;
  uint64_t start_ = 0, hour_ = 0;
  std::optional<uint64_t> readable_, covered_;
  bool finished_ = false;
  bool shown_ = false;
  float fade_from_ = 0;
  uint64_t fade_at_ = 0;
};
}
