#include "ff/gamepads.hpp"
#include <unistd.h>
#include <set>
#include <stdexcept>
namespace fs = std::filesystem;
namespace {
void write(const fs::path& path, const std::string& text) {
  fs::create_directories(path.parent_path());
  std::ofstream(path) << text;
}
}
int main() {
  char pattern[] = "/tmp/ff-gamepads-XXXXXX";
  const fs::path root = mkdtemp(pattern);
  const auto sys = root / "sys", udev = root / "udev", dev = root / "dev";
  // name, major:minor, udev record, whether the node exists
  struct Node { const char* name; const char* id; const char* record; bool node; };
  for (const Node& n : std::initializer_list<Node>{
           {"js0", "13:0", "E:ID_INPUT=1\nE:ID_INPUT_JOYSTICK=1\n", true},
           {"event14", "13:78", "E:ID_INPUT=1\nE:ID_INPUT_JOYSTICK=1\nE:ID_INPUT_KEY=1\n", true},
           {"event3", "13:67", "E:ID_INPUT=1\nE:ID_INPUT_KEYBOARD=1\nE:ID_INPUT_KEY=1\n", true},
           {"event0", "13:64", "E:ID_INPUT=1\nE:ID_INPUT_KEY=1\n", true},
           {"event20", "13:84", "E:ID_INPUT_JOYSTICK=0\n", true},           // explicitly not a pad
           {"event21", "13:85", "E:ID_INPUT_JOYSTICK=1\n", false},          // pad record, node gone
           {"event22", "13:86", "", true}}) {                               // udev has not tagged it yet
    write(sys / n.name / "dev", std::string(n.id) + "\n");
    if (*n.record) write(udev / ("c" + std::string(n.id)), n.record);
    if (n.node) write(dev / n.name, "");
  }
  fs::create_directories(sys / "input7");  // the parent device has no node
  std::set<std::string> found;
  for (const auto& pad : ff::gamepad_nodes(sys, udev, dev)) {
    if (pad.record.parent_path() != udev) throw std::runtime_error("record outside udev data");
    found.insert(pad.node.filename().string());
  }
  if (found != std::set<std::string>{"event14", "js0"}) throw std::runtime_error("wrong gamepad nodes");
  if (!ff::gamepad_nodes(root / "missing", udev, dev).empty()) throw std::runtime_error("no input class, no pads");
  fs::remove_all(root);
}
