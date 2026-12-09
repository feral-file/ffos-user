// Load only the role needed in this process. In particular, the limited-address-
// space media decoder must not map Chromium or initialize the Go runtime.
#include <dlfcn.h>
#include <filesystem>
#include <iostream>
#include <string_view>

int launch_sandbox(int argc, char** argv);
__attribute__((no_stack_protector)) int main(int argc, char** argv) {
  std::string_view role = argc > 1 ? argv[1] : "";
  const char* library = "libff_host.so";
  const char* symbol = "ff_host";
  bool cef_child = false;
  if (role == "--launch-browser" || role == "--launch-media") return launch_sandbox(argc, argv);
  if (role == "host" || role == "host-lan" || role == "inside" ||
      role == "serve" || role == "serve-lan" || role == "relay") {
    library = "libff_network.so";
    symbol = "ff_network";
  } else if (role == "--decode") {
    library = "media/libff_decode.so";
    symbol = "ff_decode";
  } else {
    for (int i = 1; i < argc; ++i) {
      const std::string_view argument = argv[i];
      if (argument == "--cef" || argument.starts_with("--type=")) {
        library = "libff_browser.so";
        symbol = "ff_browser";
        if (argument.starts_with("--type=")) {
          cef_child = true;
          break;
        }
      }
    }
  }
  std::error_code executable_error;
  auto executable = std::filesystem::canonical("/proc/self/exe", executable_error);
  // The headless worker gives Chromium an absolute subprocess path. A
  // sandboxed child may be unable to resolve its executable through procfs.
  if (executable_error && cef_child) {
    const std::filesystem::path child_path(argv[0]);
    if (child_path.is_absolute() && child_path.filename() == "feral-display")
      executable = std::filesystem::canonical(child_path, executable_error);
  }
  if (executable_error) {
    std::cerr << "Cannot resolve feral-display executable: " << executable_error.message() << '\n';
    return 1;
  }
  const auto path = executable.parent_path() / library;
  void* module = dlopen(path.c_str(), RTLD_NOW | RTLD_LOCAL);
  auto entry = module ? reinterpret_cast<int (*)(int,char**)>(dlsym(module, symbol)) : nullptr;
  if (!entry) {
    std::cerr << dlerror() << '\n';
    return 1;
  }
  return entry(argc, argv);
}
