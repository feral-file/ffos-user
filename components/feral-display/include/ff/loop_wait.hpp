#pragma once
#include <poll.h>
#include <chrono>
#include <thread>
#include <vector>

namespace ff {
// The wait between two passes of the host loop. The loop polls everything it
// serves, so a fixed 4 ms sleep added up to 4 ms to each hand-over of a frame:
// Cage reports a presentation, the browser is told and commits the next frame,
// the host draws it. Two such waits per frame made a work that renders in time
// miss every other refresh or so (a 16/33 ms mix, about 47 fps at 60 Hz).
//
// Waking when one of `fds` is readable removes those waits while an idle loop
// still runs once per `ceiling`. The loop only watches the descriptors here; it
// reads them in its next pass. `floor` bounds the pass rate if a descriptor
// stays readable because nothing in that pass drained it.
inline void loop_wait(const std::vector<int>& fds, std::chrono::milliseconds floor,
                      std::chrono::milliseconds ceiling) {
  std::this_thread::sleep_for(floor);
  std::vector<pollfd> watched;
  for (int fd : fds)
    if (fd >= 0) watched.push_back({fd, POLLIN, 0});
  // EINTR and errors end the wait early; the next pass handles the cause.
  ::poll(watched.data(), watched.size(), static_cast<int>((ceiling - floor).count()));
}
}
