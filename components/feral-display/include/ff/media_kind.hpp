#pragma once
#include "ff/json.hpp"
namespace ff {
inline constexpr char local_artworks[] = "/home/feralfile/artworks/";
std::string local_artwork_name(const std::string& source);
 // A source controld reads itself and keeps in the offline store: its host is
 // under .invalid, so a file the store does not hold must fail, never go out.
 bool virtual_cache_source(const std::string& source);
 // The virtual sources that run with no network at all. An onchfs work is
 // whole by construction; a web3 or IPFS page may still load a library.
 bool isolated_source(const std::string& source);
 // A work read by its IPFS address (controld contentpath/ipfs.go).
 bool addressed_source(const std::string& source);
 // The item as it is loaded: from the device's own copy when controld named
 // one in ffLocalSource. Everything else (identity, status, history, the app)
 // keeps the item's own source.
 Json loaded_item(const Json& item);
bool native_raster(const Json& item); bool native_media(const Json& item); }
