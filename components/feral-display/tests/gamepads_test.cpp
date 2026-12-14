#include "ff/gamepads.hpp"
#include <unistd.h>
#include <set>
#include <stdexcept>
namespace fs = std::filesystem;
using namespace std::chrono;
namespace {
void write(const fs::path& path, const std::string& text) {
  fs::create_directories(path.parent_path());
  std::ofstream(path) << text;
}
std::set<std::string> names(const std::vector<ff::GamepadNode>& pads) {
  std::set<std::string> found;
  for (const auto& pad : pads) found.insert(pad.node.filename().string());
  return found;
}
void check(bool ok, const char* what) {
  if (!ok) throw std::runtime_error(what);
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
           {"event20", "13:84", "E:ID_INPUT_JOYSTICK=0\n", true},  // explicitly not a pad
           {"event21", "13:85", "E:ID_INPUT_JOYSTICK=1\n", false}, // pad record, node gone
           {"event22", "13:86", "", true}}) {                      // udev has not tagged it yet
    write(sys / n.name / "dev", std::string(n.id) + "\n");
    if (*n.record) write(udev / ("c" + std::string(n.id)), n.record);
    if (n.node) write(dev / n.name, "");
  }
  fs::create_directories(sys / "input7");  // the parent device has no node

  // Only joysticks with a node qualify, each with its udev record and inode.
  const auto launched = ff::gamepad_nodes(sys, udev, dev);
  check(names(launched) == std::set<std::string>{"event14", "js0"}, "wrong gamepad nodes");
  for (const auto& pad : launched) check(pad.record.parent_path() == udev && pad.inode != 0, "record or inode");
  check(ff::gamepad_nodes(root / "missing", udev, dev).empty(), "no input class, no pads");

  // Arrivals restart a work; the same pads, or fewer, do not.
  check(!ff::gamepad_arrived(launched, launched), "same pads restarted");
  check(!ff::gamepad_arrived(launched, {launched.front()}), "a pad leaving restarted");
  check(!ff::gamepad_arrived(launched, {}), "every pad leaving restarted");
  check(ff::gamepad_arrived({}, launched), "first pad ignored");
  write(sys / "js1" / "dev", "13:1\n");
  write(udev / "c13:1", "E:ID_INPUT_JOYSTICK=1\n");
  write(dev / "js1", "");
  check(ff::gamepad_arrived(launched, ff::gamepad_nodes(sys, udev, dev)), "second pad ignored");
  fs::remove_all(sys / "js1");

  // A pad that reconnects under the same name is a new node. Replace it by
  // rename so the old inode is still held when the new one is made.
  write(dev / "js0.new", "");
  fs::rename(dev / "js0.new", dev / "js0");
  check(ff::gamepad_arrived(launched, ff::gamepad_nodes(sys, udev, dev)), "reconnected pad ignored");

  // The host reads sysfs at most once per interval, and again after it.
  ff::GamepadScan scan(seconds(1), sys, udev, dev);
  const auto start = steady_clock::now();
  check(names(scan.at(start)) == std::set<std::string>{"event14", "js0"}, "first scan");
  fs::remove(dev / "event14");
  check(scan.at(start + milliseconds(900)).size() == 2, "rescanned inside the interval");
  check(names(scan.at(start + seconds(1))) == std::set<std::string>{"js0"}, "no rescan after the interval");
  fs::remove_all(root);
}
