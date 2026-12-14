#include "ff/overlay.hpp"
#include <algorithm>
#include <cmath>
#include <set>

namespace ff {
namespace {
std::string trim(std::string value) {
  auto first=value.find_first_not_of(" \t\r\n");
  if(first==std::string::npos)return "";
  return value.substr(first,value.find_last_not_of(" \t\r\n")-first+1);
}
bool http_url(const std::string& url) {
  auto start=url.starts_with("https://")?8u:url.starts_with("http://")?7u:0u;
  if(!start || url.size()<=start || url.find_first_of(" \t\r\n")!=std::string::npos)return false;
  auto end=url.find_first_of("/?#",start);return (end==std::string::npos?url.size():end)>start;
}
std::string wifi_escape(const std::string& value) {
  std::string out;for(char c:value){if(c=='\\'||c==';'||c==','||c==':'||c=='"')out+='\\';out+=c;}return out;
}
}
void validate_overlay(const Json& p) {
  fields(p,{"owner","state","fields"});
  auto owner=string_field(p,"owner",32),state=string_field(p,"state",64);
  require(owner=="setup"||owner=="pairing"||owner=="recovery"||owner=="offline_cache","invalid_params","Invalid overlay owner");
  auto f=p.value("fields",Json::object());
  require(f.is_object()&&p.dump().size()<=16384,"invalid_params","Invalid overlay payload");
  for(auto key:{"title","reason","ssid","password","device_name","version","pairingCode","browserName","url","portal_url"})
    if(f.contains(key)) require(f[key].is_string()&&f[key].get_ref<const std::string&>().size()<=2048&&f[key].get_ref<const std::string&>().find('\0')==std::string::npos,"invalid_params","Invalid overlay text");
  if(owner=="offline_cache"){
    require(state=="downloading"||state=="hidden","unsupported","Unsupported offline_cache overlay state");
    fields(f,{"title","reason","current","total"});
    for(auto key:{"current","total"})
      if(f.contains(key)) require(f[key].is_number_integer()&&f[key].get<int64_t>()>=1&&f[key].get<int64_t>()<=100000,"invalid_params","Invalid offline_cache counter");
    return;
  }
  if(owner!="setup")return; // Pairing/recovery schemas are migrated separately.
  static const std::set<std::string> states{"softap_qr","joining","join_failed","updating","claim_qr","ready","hidden","scanning","finalizing","factory_reset","connecting","setup_error"};
  require(states.contains(state),"unsupported","Unsupported setup overlay state");
  fields(f,{"reason","ssid","password","portal_url","client_attached","passive","url","device_name","version","progress"});
  // Wi-Fi escaping can double byte length; cap credentials well below QR
  // byte-mode capacity instead of accepting a panel with an unencodable code.
  if(f.contains("passive"))require((state=="softap_qr" || state=="scanning") && f["passive"].is_boolean(),"invalid_params","Invalid passive setup flag");
  if(f.contains("password"))require(f["password"].get_ref<const std::string&>().size()<=128,"invalid_params","SoftAP password exceeds 128 bytes");
  if(f.contains("client_attached"))require(f["client_attached"].is_boolean(),"invalid_params","client_attached must be boolean");
  if(f.contains("progress"))require(f["progress"].is_number()&&std::isfinite(f["progress"].get<double>()),"invalid_params","progress must be finite");
  if(state=="softap_qr")require(f.contains("ssid")&&!f["ssid"].get_ref<const std::string&>().empty()&&f["ssid"].get_ref<const std::string&>().size()<=128,"invalid_params","SoftAP SSID is required");
  if(state=="claim_qr")require(f.contains("url")&&http_url(f["url"].get<std::string>()),"invalid_params","Claim QR requires an HTTP(S) URL");
}
namespace {
// Only these escaped values may enter the trusted Pango template markup.
std::string markup_text(const std::string& value) {
  std::string result;
  for (char c : value) {
    if (c == '&') result += "&amp;";
    else if (c == '<') result += "&lt;";
    else if (c == '>') result += "&gt;";
    else result += c;
  }
  return result;
}
std::string bold(const std::string& value) { return "<b>" + markup_text(value) + "</b>"; }
}

OverlayPanel overlay_panel(const Json& p) {
  using enum PanelStyle;
  OverlayPanel panel;
  const auto f = p.value("fields", Json::object());
  const auto state = p.value("state", "");
  const auto owner = p.value("owner", "");
  const auto reason = markup_text(trim(f.value("reason", "")));
  auto& lines = panel.before_qr;

  if (owner == "pairing") {
    auto browser = trim(f.value("browserName", ""));
    if (browser.empty()) browser = "the browser";
    if (state == "pairing_code") {
      lines = {{title, "Pairing code"}, {code, markup_text(f.value("pairingCode", ""))},
               {subtitle, "Enter it on the website that wants to play art on this Art Computer."}};
    } else if (state == "creating_token") {
      lines = {{title, "Connecting " + markup_text(browser) + " to this Art Computer…"}};
    } else {
      if (browser.front() >= 'a' && browser.front() <= 'z') browser.front() -= 'a' - 'A';
      lines = {{title, markup_text(browser) + " wants to play art on this Art Computer."},
               {subtitle, "Open the Feral File app, go to Settings &gt; Art Computer, and approve the request."}};
    }
  } else if (owner == "offline_cache") {
    if (state == "downloading") {
      lines = {{title, "Downloading for offline display"}};
      const int cur = f.value("current", 0), tot = f.value("total", 0);
      if (cur > 0 && tot > 0)
        lines.push_back({subtitle, std::to_string(cur) + " of " + std::to_string(tot)});
      else if (!reason.empty())
        lines.push_back({subtitle, reason});
      lines.push_back({note, "Your display will resume when finished."});
    }
  } else if (owner != "setup") {
    lines = {{title, markup_text(f.value("title", state))}, {subtitle, reason}};
    panel.qr = f.value("url", "");
  } else if (state == "softap_qr") {
    const auto ssid = f.value("ssid", ""), password = f.value("password", "");
    const auto url = trim(f.value("portal_url", ""));
    // One join panel, as on the 3.1.0 player: a phone attaching to the
    // hotspot (`client_attached`) does not change it. The fallback lines
    // already carry a phone that got no prompt to the setup page.
    lines = {{title, "Scan the QR code, then follow your phone's prompt to connect"}};
    if (!reason.empty()) lines.push_back({compact, reason});
    panel.qr = "WIFI:T:" + std::string(password.empty() ? "nopass" : "WPA") + ";S:" + wifi_escape(ssid) + ";";
    if (!password.empty()) panel.qr += "P:" + wifi_escape(password) + ";";
    panel.qr += ";";
    panel.after_qr = {{compact, "Nothing opened? Wi-Fi Settings → " + bold(ssid) + "\n" +
        (password.empty() ? "" : "Password " + bold(password) + " · ") + "Keep connected" +
        (url.empty() ? "" : "\nStill stuck? Mobile data/VPN off → " + bold(url))}};
  } else if (state == "claim_qr") {
    // The code is the only way to set up the first owner, from any network:
    // this panel must not ask the phone to join the device's Wi-Fi.
    panel.qr = f.value("url", "");
    lines = {{title, "Pair with the Feral File app"},
             {step, "Scan this code with your phone's camera or the Feral File app."}};
    if (!panel.qr.empty())
      panel.after_qr = {{note, "Keep this code private: it can be used to pair with this Art Computer."}};
  } else if (state == "joining") {
    lines = {{title, "Connecting to Wi-Fi"}};
  } else if (state == "updating" || state == "factory_reset") {
    lines = {{title, state == "updating" ? "Updating software" : "Resetting to factory settings"}};
    if (state == "updating" && f.contains("progress")) {
      const int percent = std::round(std::clamp(f["progress"].get<double>(), 0.0, 100.0));
      lines.push_back({subtitle, std::to_string(percent) + "%"});
    }
    lines.push_back({subtitle, "Don't unplug it."});
  }
  // scanning, connecting, finalizing, join_failed and setup_error are
  // narration only and paint nothing, as on the 3.1.0 player: a screen stays
  // only when the person has to do something or has to not do something
  // (feral-file#3635). They are still admitted so controld can send them.
  return panel;
}
}
