#include "ff/artwork_cache.hpp"
#include <stdexcept>

int main() {
  const auto expect = [](const std::string& got, const std::string& wanted) {
    if (got != wanted) throw std::runtime_error("Unexpected URL: " + got + " (wanted " + wanted + ")");
  };
  const auto expect_count = [](size_t got, size_t wanted) {
    if (got != wanted)
      throw std::runtime_error("Unexpected attempt count: " + std::to_string(got) + " (wanted " +
                               std::to_string(wanted) + ")");
  };
  const std::string cid = "QmePX7dqW9WFdm1rvNc5hmVmyJ2JdWbKxpCGzyEFPTCuRT";
  const std::string path = "/ipfs/" + cid + "/lib.js";
  const std::string feralfile = "https://ipfs.feralfile.com", filebase = "https://ipfs.filebase.io",
                    pinata = "https://gateway.pinata.cloud";
  ff::Json sources = {{"gatewayHosts", {"dweb.link"}}, {"gateways", {feralfile, filebase, pinata}},
                      {"userAgent", "feral-player/2.0"}};

  // A retired host's CID goes to the first gateway; each refusal moves the
  // whole work to the next one, and the walk ends with the list.
  {
    const std::string source = "https://dweb.link" + path;
    ff::Json item = {{"source", source}};
    expect_count(ff::artwork_route_attempts(sources, item), 3);
    expect(ff::artwork_route(sources, item, source).url, feralfile + path);
    expect(ff::artwork_route(sources, item, source, 1).url, filebase + path);
    expect(ff::artwork_route(sources, item, source, 2).url, pinata + path);
    // Past the list nothing cycles: the first route is all that is left.
    expect(ff::artwork_route(sources, item, source, 3).url, feralfile + path);
    // A non-CID path on the retired host keeps the User-Agent rule.
    const auto page = ff::artwork_route(sources, item, "https://dweb.link/about", 1);
    expect(page.url, "https://dweb.link/about");
    expect(page.user_agent, "feral-player/2.0");
  }
  // A work addressed on a gateway that is not listed (Rarible, which now
  // blocks the device) is loaded there first, then on every gateway in turn.
  {
    const std::string source = "https://ipfs.raribleuserdata.com/ipfs/" + cid + "?fxhash=oo1";
    ff::Json item = {{"source", source}};
    expect_count(ff::artwork_route_attempts(sources, item), 4);
    expect(ff::artwork_route(sources, item, source).url, source);
    // The query survives and a bare CID with a query gains its directory slash.
    expect(ff::artwork_route(sources, item, source, 1).url, feralfile + "/ipfs/" + cid + "/?fxhash=oo1");
    expect(ff::artwork_route(sources, item, source, 3).url, pinata + "/ipfs/" + cid + "/?fxhash=oo1");
    // The work's own files follow its document to the gateway that served it,
    // including another CID on the same host; other hosts are left alone.
    const std::string sub = "https://ipfs.raribleuserdata.com/ipfs/" + cid + "/main.js?v=2";
    expect(ff::artwork_route(sources, item, sub, 2).url, filebase + "/ipfs/" + cid + "/main.js?v=2");
    expect(ff::artwork_route(sources, item, "https://cdn.example/p5.js", 2).url, "https://cdn.example/p5.js");
  }
  // A route the media-health probe saw serving the work goes first, and the
  // gateways follow without trying that host twice. Filebase's CSP blocks an
  // fxhash bootstrap; the player detects that and moves on to the next.
  for (const auto& observed : {filebase, pinata}) {
    const std::string source = "https://dweb.link" + path;
    ff::Json item = {{"source", source}, {"ffObservedGateway", observed + path}};
    expect_count(ff::artwork_route_attempts(sources, item), 3);
    expect(ff::artwork_route(sources, item, source).url, observed + path);
    expect(ff::artwork_route(sources, item, source, 1).url, feralfile + path);
    expect(ff::artwork_route(sources, item, source, 2).url,
           (observed == filebase ? pinata : filebase) + path);
  }
  // Only content-addressed sources have other gateways to try.
  {
    ff::Json item = {{"source", "https://example.org/work.html"}};
    expect_count(ff::artwork_route_attempts(sources, item), 1);
    expect(ff::artwork_route(sources, item, "https://example.org/work.html", 1).url, "https://example.org/work.html");
    expect_count(ff::artwork_route_attempts(ff::Json{{"gatewayHosts", {"dweb.link"}}}, {{"source", "https://dweb.link" + path}}), 1);
  }
  // Without gateways a retired host keeps only the User-Agent rule.
  {
    ff::Json bare = {{"gatewayHosts", {"dweb.link"}}, {"userAgent", "feral-player/2.0"}};
    const auto route = ff::artwork_route(bare, {{"source", "https://dweb.link" + path}}, "https://dweb.link" + path);
    expect(route.url, "https://dweb.link" + path);
    expect(route.user_agent, "feral-player/2.0");
  }
  expect(ff::gateway_host("https://IPFS.FeralFile.com/ipfs/" + cid + "?secret=1"), "ipfs.feralfile.com");

  // Every host heals a bare CID with a query; other shapes pass untouched.
  expect(ff::gateway_document_url("https://unlisted.example/ipfs/" + cid + "?fxhash=oo1"),
         "https://unlisted.example/ipfs/" + cid + "/?fxhash=oo1");
  expect(ff::gateway_document_url("https://unlisted.example/ipfs/" + cid + "/?fxhash=oo1"),
         "https://unlisted.example/ipfs/" + cid + "/?fxhash=oo1");
  expect(ff::gateway_document_url("https://dweb.link" + path), "https://dweb.link" + path);
  expect(ff::gateway_document_url("https://example.org/work?seed=1"), "https://example.org/work?seed=1");
  // display_mode is appended the way ff-player did, byte for byte.
  expect(ff::display_mode_url("https://example.org/work", false), "https://example.org/work?display_mode=fit");
  expect(ff::display_mode_url("https://example.org/work?seed=1", true), "https://example.org/work?seed=1&display_mode=crop");
  expect(ff::display_mode_url("https://example.org/work?", false), "https://example.org/work?&display_mode=fit");
  expect(ff::display_mode_url("https://example.org/work?a=1#frag?x", false), "https://example.org/work?a=1&display_mode=fit#frag?x");
  expect(ff::display_mode_url("https://example.org/work#frag", true), "https://example.org/work?display_mode=crop#frag");
  expect(ff::display_mode_url("data:text/html,<p>?x</p>", true), "data:text/html,<p>?x</p>");
}
