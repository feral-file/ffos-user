#include "ff/loop_wait.hpp"
#include <unistd.h>
#include <stdexcept>
using namespace std::chrono;
int main() {
  int fds[2];
  if (pipe(fds) != 0) throw std::runtime_error("pipe");
  auto timed = [&](const std::vector<int>& watched) {
    auto start = steady_clock::now();
    ff::loop_wait(watched, milliseconds(1), milliseconds(200));
    return duration_cast<milliseconds>(steady_clock::now() - start).count();
  };
  // Nothing to do: one pass per ceiling, with or without descriptors.
  if (timed({}) < 190 || timed({fds[0], -1}) < 190) throw std::runtime_error("idle wait ended early");
  // Work arrived: wake at once, but never faster than the floor.
  if (write(fds[1], "x", 1) != 1) throw std::runtime_error("write");
  auto woke = timed({-1, fds[0]});
  if (woke < 1 || woke > 100) throw std::runtime_error("readable descriptor did not end the wait");
}
