#pragma once
#include <sys/stat.h>
#include <chrono>
#include <cstdint>
#include <filesystem>
#include <fstream>
#include <string>
#include <vector>

namespace ff {
// A gamepad a web work may read through the Gamepad API: its device node, the
// udev record that tells Chromium it is a joystick, and the node's inode. A pad
// that reconnects (a Bluetooth pad waking up) often gets the same name back,
// but always a new inode, so the inode is what tells the two apart.
struct GamepadNode {
  std::filesystem::path node;
  std::filesystem::path record;
  uint64_t inode = 0;
};

// The input nodes udev tags as joysticks (ID_INPUT_JOYSTICK=1), evdev and
// joydev alike: Chromium enumerates them through libudev and reads the joydev
// node. Keyboards, pointers, buttons and audio jacks never qualify, so a work
// gains a pad without seeing keystrokes. Roots are parameters so a test can
// supply a fake tree.
inline std::vector<GamepadNode> gamepad_nodes(const std::filesystem::path& sys_input = "/sys/class/input",
                                              const std::filesystem::path& udev_data = "/run/udev/data",
                                              const std::filesystem::path& dev_input = "/dev/input") {
  namespace fs = std::filesystem;
  std::vector<GamepadNode> pads;
  std::error_code none;
  for (const auto& entry : fs::directory_iterator(sys_input, none)) {
    std::string id;
    if (!std::getline(std::ifstream(entry.path() / "dev"), id) || id.empty()) continue;
    GamepadNode pad{dev_input / entry.path().filename(), udev_data / ("c" + id)};
    std::ifstream record(pad.record);
    bool joystick = false;
    for (std::string line; std::getline(record, line);) joystick |= line == "E:ID_INPUT_JOYSTICK=1";
    struct stat node{};
    if (!joystick || ::stat(pad.node.c_str(), &node) != 0) continue;
    pad.inode = node.st_ino;
    pads.push_back(pad);
  }
  return pads;
}

// The sandbox fixes a worker's pads when it starts, and Chromium inside cannot
// hear hotplug events, so a pad that arrives later needs a new worker. Only an
// arrival counts: a pad that leaves (asleep, out of range) restarts nothing.
inline bool gamepad_arrived(const std::vector<GamepadNode>& launched, const std::vector<GamepadNode>& present) {
  for (const auto& pad : present) {
    bool known = false;
    for (const auto& had : launched) known |= had.node == pad.node && had.inode == pad.inode;
    if (!known) return true;
  }
  return false;
}

// The host's view of connected pads, read at most once per `interval` so the
// frame loop never walks sysfs on every pass.
class GamepadScan {
 public:
  explicit GamepadScan(std::chrono::steady_clock::duration interval = std::chrono::seconds(1),
                       std::filesystem::path sys_input = "/sys/class/input",
                       std::filesystem::path udev_data = "/run/udev/data",
                       std::filesystem::path dev_input = "/dev/input")
      : interval_(interval), sys_input_(std::move(sys_input)), udev_data_(std::move(udev_data)),
        dev_input_(std::move(dev_input)) {}
  const std::vector<GamepadNode>& at(std::chrono::steady_clock::time_point now) {
    if (!scanned_ || now - last_ >= interval_) {
      pads_ = gamepad_nodes(sys_input_, udev_data_, dev_input_);
      last_ = now;
      scanned_ = true;
    }
    return pads_;
  }

 private:
  std::chrono::steady_clock::duration interval_;
  std::filesystem::path sys_input_, udev_data_, dev_input_;
  std::vector<GamepadNode> pads_;
  std::chrono::steady_clock::time_point last_;
  bool scanned_ = false;
};
}
