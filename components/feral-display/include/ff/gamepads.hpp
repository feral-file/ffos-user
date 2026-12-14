#pragma once
#include <filesystem>
#include <fstream>
#include <string>
#include <vector>

namespace ff {
// A gamepad a web work may read through the Gamepad API: its device node and
// the udev record that tells Chromium it is a joystick.
struct GamepadNode {
  std::filesystem::path node;
  std::filesystem::path record;
};

// The input nodes udev tags as joysticks (ID_INPUT_JOYSTICK=1), evdev and
// joydev alike: Chromium enumerates them through libudev and reads the joydev
// node. Keyboards, pointers, buttons and audio jacks never qualify, so a work
// gains a pad without seeing keystrokes. Roots are parameters so a test can
// supply a fake tree; the sandbox passes /sys/class/input, /run/udev/data and
// /dev/input.
inline std::vector<GamepadNode> gamepad_nodes(const std::filesystem::path& sys_input,
                                              const std::filesystem::path& udev_data,
                                              const std::filesystem::path& dev_input) {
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
    if (joystick && fs::exists(pad.node, none)) pads.push_back(pad);
  }
  return pads;
}
}
