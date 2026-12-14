// Single native Wayland browser view. The FF1 host owns navigation over its
// inherited engine pipes. A probe profile loads the fixed benchmark directly.
#include "include/cef_app.h"
#include "capture_stream.hpp"
#include "include/cef_client.h"
#include "include/cef_command_line.h"
#include "include/cef_render_handler.h"
#include "include/cef_task.h"
#include "include/views/cef_browser_view.h"
#include "include/views/cef_browser_view_delegate.h"
#include "include/views/cef_window.h"
#include "include/views/cef_fill_layout.h"
#include "include/views/cef_window_delegate.h"
#include <csignal>
#include <filesystem>
#include <functional>
#include <iostream>
#include <sys/stat.h>

namespace {
volatile std::sig_atomic_t stopping=0;
void stop(int){stopping=1;}
class Client : public CefClient,public CefLifeSpanHandler,public CefContextMenuHandler {
 public:
  CefRefPtr<CefLifeSpanHandler> GetLifeSpanHandler() override{return this;}
  CefRefPtr<CefContextMenuHandler> GetContextMenuHandler() override{return this;}
  // Context menus are denied (docs/ARCHITECTURE.md), as in ArtworkClient. A
  // right button reaches this view from any phone on the device's network
  // (input is LAN-open, ffos-user control/tiers.go); CEF's default menu would
  // put Back, Print and View Source over the work, outside the presented work.
  void OnBeforeContextMenu(CefRefPtr<CefBrowser>, CefRefPtr<CefFrame>,
                           CefRefPtr<CefContextMenuParams>, CefRefPtr<CefMenuModel> model) override {
    model->Clear();
  }
  // This process owns one artwork. A popup must never take the display or
  // trigger the main window's shutdown path when the host dismisses it.
  bool OnBeforePopup(CefRefPtr<CefBrowser>, CefRefPtr<CefFrame>, int, const CefString&,
                     const CefString&, cef_window_open_disposition_t, bool,
                     const CefPopupFeatures&, CefWindowInfo&, CefRefPtr<CefClient>&,
                     CefBrowserSettings&, CefRefPtr<CefDictionaryValue>&, bool*) override {
    return true;
  }
  void OnBeforeClose(CefRefPtr<CefBrowser>) override{CefQuitMessageLoop();}
 private: IMPLEMENT_REFCOUNTING(Client);
};
class HeadlessClient final : public Client, public CefRenderHandler {
 public:
  CefRefPtr<CefRenderHandler> GetRenderHandler() override { return this; }
  void GetViewRect(CefRefPtr<CefBrowser>, CefRect& rect) override {
    rect = CefRect(0, 0, 1024, 768);
  }
  // Capture uses DevTools for screenshots and network events.
  void OnPaint(CefRefPtr<CefBrowser>, PaintElementType, const RectList&,
               const void*, int, int) override {}
};
class BrowserDelegate final : public CefBrowserViewDelegate {
 public:
  cef_runtime_style_t GetBrowserRuntimeStyle() override{return CEF_RUNTIME_STYLE_ALLOY;}
 private: IMPLEMENT_REFCOUNTING(BrowserDelegate);
};
class WindowDelegate final : public CefWindowDelegate {
 public:
  WindowDelegate(CefRefPtr<CefBrowserView> view, bool fullscreen):view_(view),fullscreen_(fullscreen){}
  void OnWindowCreated(CefRefPtr<CefWindow> window) override{
    window->SetToFillLayout();window->AddChildView(view_);window->SetTitle("Feral File artwork");
    if (fullscreen_) window->SetFullscreen(true);
    window->Show();
  }
  void OnWindowDestroyed(CefRefPtr<CefWindow>) override{view_=nullptr;}
  bool CanClose(CefRefPtr<CefWindow>) override{
    auto browser=view_?view_->GetBrowser():nullptr;
    return !browser||browser->GetHost()->TryCloseBrowser();
  }
  bool IsFrameless(CefRefPtr<CefWindow>) override{return true;}
  cef_runtime_style_t GetWindowRuntimeStyle() override{return CEF_RUNTIME_STYLE_ALLOY;}
 private:
  CefRefPtr<CefBrowserView> view_;
  bool fullscreen_;
  IMPLEMENT_REFCOUNTING(WindowDelegate);
};
class ShutdownTask final : public CefTask {
 public:
  explicit ShutdownTask(std::function<void()> close):close_(std::move(close)){}
  void Execute() override{
    if(stopping){close_();return;}
    CefPostDelayedTask(TID_UI,this,50);
  }
 private:
  std::function<void()> close_;
  IMPLEMENT_REFCOUNTING(ShutdownTask);
};
class App final : public CefApp,public CefBrowserProcessHandler {
 public:
  CefRefPtr<CefBrowserProcessHandler> GetBrowserProcessHandler() override{return this;}
  void OnContextInitialized() override{
    auto command = CefCommandLine::GetGlobalCommandLine();
    const auto start_url = command->GetSwitchValue("ffos-start-url").ToString();
    const auto initial_url = start_url.empty() ? "about:blank" : start_url;
    CefBrowserSettings settings;
    if (command->HasSwitch("ffos-headless")) {
      CefWindowInfo window;
      window.SetAsWindowless(0);
      window.runtime_style = CEF_RUNTIME_STYLE_ALLOY;
      auto browser = CefBrowserHost::CreateBrowserSync(window, new HeadlessClient,
          initial_url, settings, nullptr, CefRequestContext::GetGlobalContext());
      if (!browser) {
        std::cerr << "Cannot create the off-screen browser\n";
        CefQuitMessageLoop();
        return;
      }
      CefPostDelayedTask(TID_UI, new ShutdownTask([browser] { browser->GetHost()->CloseBrowser(true); }), 50);
      return;
    }
    std::ifstream index("/streams/index.json");
    if (index) {
      CefRefPtr<CaptureFactory> factory = new CaptureFactory(nlohmann::json::parse(index));
      auto context = CefRequestContext::GetGlobalContext();
      if (!context->RegisterSchemeHandlerFactory("https", "", factory) ||
          !context->RegisterSchemeHandlerFactory("http", "", factory)) {
        std::cerr << "Cannot register captured response streams\n";
        CefQuitMessageLoop();
        return;
      }
    }
#ifdef FF_VIEWS_BENCHMARK
    const auto view_url = command->HasSwitch("probe-profile") ? "http://127.0.0.1:18990/grit-fixed.html" : initial_url;
#else
    const auto& view_url = initial_url;
#endif
    auto view=CefBrowserView::CreateBrowserView(new Client,
      view_url,settings,nullptr,
      CefRequestContext::GetGlobalContext(),new BrowserDelegate);
    // Cage sizes the factory window. A fullscreen request before its first
    // Wayland configure can abort Cage, unlike the artwork compositor.
    auto window=CefWindow::CreateTopLevelWindow(new WindowDelegate(view, start_url.empty()));
    CefPostDelayedTask(TID_UI,new ShutdownTask([window] { window->Close(); }),50);
  }
 private: IMPLEMENT_REFCOUNTING(App);
};
}
extern "C" NO_STACK_PROTECTOR int ff_browser(int argc,char** argv){
  umask(0077);CefMainArgs args(argc,argv);CefRefPtr<App> app=new App;
  int child=CefExecuteProcess(args,app,nullptr);if(child>=0)return child;
  auto command=CefCommandLine::CreateCommandLine();command->InitFromArgv(argc,argv);
  auto profile=command->GetSwitchValue("user-data-dir").ToString();
#ifdef FF_VIEWS_BENCHMARK
  if(profile.empty())profile=command->GetSwitchValue("probe-profile").ToString();
#endif
  if(profile.empty()){std::cerr<<"A private browser profile is required\n";return 2;}
  CefSettings settings;CefString(&settings.root_cache_path)=std::filesystem::absolute(profile).string();
  settings.windowless_rendering_enabled = command->HasSwitch("ffos-headless");
  if (settings.windowless_rendering_enabled)
    CefString(&settings.browser_subprocess_path) = std::filesystem::canonical("/proc/self/exe").string();
  if(command->HasSwitch("disk-cache-dir") || command->HasSwitch("ffos-persistent-profile"))
    CefString(&settings.cache_path)=(std::filesystem::absolute(profile)/"Default").string();
  if(!CefInitialize(args,settings,app,nullptr))return 1;
  std::signal(SIGTERM,stop);std::signal(SIGINT,stop);
  CefRunMessageLoop();CefShutdown();return 0;
}
