#pragma once
#include <cmath>

namespace ff {
// The drawn pointer follows the input position instead of jumping to it. A
// phone sends pointer motion as one batch about every 58 ms, so a pointer
// drawn at the input position stands still on most frames and jumps on the
// rest (72% of frames still, measured on an FF1). Easing spreads each batch
// over the frames until the next one. Only the drawing lags: input events
// keep the exact position.
//
// Exponential approach: each step closes the same share of the remaining
// distance for the same elapsed time, whatever the frame rate.
// Time for the drawn pointer to close 63% of the distance. Picked by eye on
// an FF1: long enough to bridge the 58 ms between batches, short enough that
// the pointer does not feel behind the finger.
inline constexpr double pointer_ease_time_ms = 45;

inline double pointer_ease(double drawn, double target, double elapsed_ms, double time_constant_ms) {
  if (time_constant_ms <= 0 || elapsed_ms < 0) return target;
  const double next = target + (drawn - target) * std::exp(-elapsed_ms / time_constant_ms);
  // Stop within half a pixel so the pointer settles and drawing can stop.
  return std::abs(target - next) < 0.5 ? target : next;
}
}  // namespace ff
