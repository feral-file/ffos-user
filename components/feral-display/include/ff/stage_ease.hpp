#pragma once
#include "ff/artwork_fade.hpp"
#include "ff/display.hpp"
#include <cmath>
#include <cstdint>
#include <string>

namespace ff {
// Margin and background changes on the work being shown ease over 200 ms, as
// ArtworkStage did on the 3.1.0 player (`padding 0.2s ease, background-color
// 0.2s ease`). A different work, the first frame or a resized output snaps:
// those are covered by the work-to-work fade instead.
class StageEase {
 public:
  static constexpr double duration_ms = 200;
  struct Stage {
    Bounds bounds;
    float red, green, blue;
    // 1 when at rest. Part of the draw key so an ease keeps drawing.
    float phase;
  };
  Stage step(const std::string& occurrence, int width, int height, Bounds bounds, unsigned rgb, uint64_t now) {
    const Stage target{bounds, ((rgb >> 16) & 255) / 255.f, ((rgb >> 8) & 255) / 255.f, (rgb & 255) / 255.f, 1};
    if (occurrence != occurrence_ || width != width_ || height != height_) {
      occurrence_ = occurrence; width_ = width; height_ = height;
      from_ = to_ = target; started_ = now; easing_ = false;
      return target;
    }
    if (!same(to_, target)) {
      from_ = at(now); to_ = target; started_ = now; easing_ = true;
    }
    return at(now);
  }
  // True while this work's stage has not come to rest at `bounds` and `rgb`.
  // Native media must stay host-composited until then: handing it to its own
  // fullscreen window mid-ease would cut the transition short. A work the
  // ease is not tracking (already direct, or not drawn yet) is never held.
  bool unsettled(const std::string& occurrence, Bounds bounds, unsigned rgb) const {
    const Stage target{bounds, ((rgb >> 16) & 255) / 255.f, ((rgb >> 8) & 255) / 255.f, (rgb & 255) / 255.f, 1};
    return occurrence == occurrence_ && (easing_ || !same(to_, target));
  }

 private:
  static bool same(const Stage& a, const Stage& b) {
    return a.bounds.x == b.bounds.x && a.bounds.y == b.bounds.y && a.bounds.width == b.bounds.width &&
           a.bounds.height == b.bounds.height && a.red == b.red && a.green == b.green && a.blue == b.blue;
  }
  Stage at(uint64_t now) {
    if (!easing_) return to_;
    const double time = double(now - started_) / duration_ms;
    if (time >= 1) { easing_ = false; return to_; }
    const float t = artwork_ease(time);
    const auto mix = [t](float a, float b) { return a + (b - a) * t; };
    const auto round = [&mix](int a, int b) { return int(std::lround(mix(float(a), float(b)))); };
    return {{round(from_.bounds.x, to_.bounds.x), round(from_.bounds.y, to_.bounds.y),
             round(from_.bounds.width, to_.bounds.width), round(from_.bounds.height, to_.bounds.height)},
            mix(from_.red, to_.red), mix(from_.green, to_.green), mix(from_.blue, to_.blue), t};
  }
  std::string occurrence_;
  int width_ = 0, height_ = 0;
  Stage from_{}, to_{};
  uint64_t started_ = 0;
  bool easing_ = false;
};
}
