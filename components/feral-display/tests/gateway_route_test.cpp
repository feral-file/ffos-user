#include "ff/artwork_cache.hpp"
#include <stdexcept>

int main() {
  const std::string path = "/ipfs/QmePX7dqW9WFdm1rvNc5hmVmyJ2JdWbKxpCGzyEFPTCuRT/lib.js";
  const std::string source = "https://dweb.link" + path;
  // A work with no observed route loads from its own URL, whatever the host.
  if (ff::artwork_route(ff::Json{{"source", source}}, source) != source) throw std::runtime_error("Unexpected route");
  // controld's observed fallback for the same content is used, on the same CID only.
  for (const std::string observed : {"https://ipfs.filebase.io", "https://gateway.pinata.cloud"}) {
    ff::Json item = {{"source", source}, {"ffObservedGateway", observed + path}};
    if (ff::artwork_route(item, source) != observed + path) throw std::runtime_error("Lost the observed route");
  }
  const auto expect = [](const std::string& got, const std::string& wanted) {
    if (got != wanted) throw std::runtime_error("Unexpected document URL: " + got + " (wanted " + wanted + ")");
  };
  // Every host heals a bare CID with a query; other shapes pass untouched.
  const std::string cid = "QmePX7dqW9WFdm1rvNc5hmVmyJ2JdWbKxpCGzyEFPTCuRT";
  expect(ff::gateway_document_url("https://unlisted.example/ipfs/" + cid + "?fxhash=oo1"),
         "https://unlisted.example/ipfs/" + cid + "/?fxhash=oo1");
  expect(ff::gateway_document_url("https://unlisted.example/ipfs/" + cid + "/?fxhash=oo1"),
         "https://unlisted.example/ipfs/" + cid + "/?fxhash=oo1");
  expect(ff::gateway_document_url(source), source);
  expect(ff::gateway_document_url("https://example.org/work?seed=1"), "https://example.org/work?seed=1");
  // display_mode is appended the way ff-player did, byte for byte.
  expect(ff::display_mode_url("https://example.org/work", false), "https://example.org/work?display_mode=fit");
  expect(ff::display_mode_url("https://example.org/work?seed=1", true), "https://example.org/work?seed=1&display_mode=crop");
  expect(ff::display_mode_url("https://example.org/work?", false), "https://example.org/work?&display_mode=fit");
  expect(ff::display_mode_url("https://example.org/work?a=1#frag?x", false), "https://example.org/work?a=1&display_mode=fit#frag?x");
  expect(ff::display_mode_url("https://example.org/work#frag", true), "https://example.org/work?display_mode=crop#frag");
  expect(ff::display_mode_url("data:text/html,<p>?x</p>", true), "data:text/html,<p>?x</p>");
}
