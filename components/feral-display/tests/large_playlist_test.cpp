// Playlists up to 10,000 items and 16 MiB (feral-file/feral-file#3597, step 3):
// the caps, selection across the whole list, and the saved layout a large
// document uses, including what a released player finds after a downgrade.
#include "ff/protocol.hpp"
#include "ff/sha256.hpp"
#include <filesystem>
#include <iostream>
#include <sqlite3.h>

namespace {
int checks = 0;
void check(bool ok, const char* why) { ++checks; if (!ok) throw std::runtime_error(why); }
// `count` items, each padded so the whole document is about `bytes` long.
ff::Json playlist(const std::string& id, size_t count, size_t bytes = 0) {
  const size_t pad = bytes > count * 80 ? bytes / count - 80 : 0;
  ff::Json items = ff::Json::array();
  for (size_t i = 0; i < count; ++i)
    // Padded in the source, the one text field long enough (16 KiB) to carry it.
    items.push_back({{"id", id + "-" + std::to_string(i)}, {"source", "https://example.org/" + std::to_string(i) + "/" + std::string(pad, 'x')},
                     {"duration", 60}});
  return {{"id", id}, {"title", "Large playlist test"}, {"items", std::move(items)}};
}
bool refused(ff::Playback& p, const ff::Json& list, const char* message) {
  try { p.command("playback.replace", {{"playlist", list}}); }
  catch (const ff::Error& error) { return error.code == "playlist_invalid" && std::string(error.what()) == message; }
  return false;
}
void present(ff::Playback& p) { auto id = p.desired()->id; p.committed(id); p.presented(id); }
std::string text_of(const std::string& file, const std::string& query) {
  const char* sql = query.c_str();
  sqlite3* db = nullptr; sqlite3_open(file.c_str(), &db);
  sqlite3_stmt* row = nullptr; sqlite3_prepare_v2(db, sql, -1, &row, nullptr);
  std::string text; if (sqlite3_step(row) == SQLITE_ROW && sqlite3_column_text(row, 0)) text = reinterpret_cast<const char*>(sqlite3_column_text(row, 0));
  sqlite3_finalize(row); sqlite3_close(db); return text;
}
void run_sql(const std::string& file, const std::string& sql) {
  sqlite3* db = nullptr; sqlite3_open(file.c_str(), &db);
  sqlite3_exec(db, sql.c_str(), nullptr, nullptr, nullptr); sqlite3_close(db);
}
ff::Json hello(ff::Protocol& wire, ff::Connection& c, const ff::Json& versions) {
  return wire.receive(c, {{"v", 1}, {"id", "hello"}, {"method", "hello"}, {"params", {{"client", "test"}, {"versions", versions}}}});
}
// A cast the way the socket server delivers it: through admit_frame().
ff::Json cast(ff::Protocol& wire, ff::Connection& c, ff::Playback& p, const ff::Json& list, const std::string& key) {
  const ff::Json request = {{"v", 1}, {"id", key}, {"method", "playback.replace"}, {"params", {{"playlist", list}}},
                            {"instance", p.instance()}, {"generation", p.generation()}, {"deadlineMs", ff::wall_ms() + 20000}, {"key", key}};
  const auto admission = ff::admit_frame(request.dump());
  return wire.receive(c, admission.request, &admission);
}
}

int main() {
  auto directory = std::filesystem::temp_directory_path() / ("ff-large-" + ff::uuid());
  std::filesystem::create_directory(directory);
  try {
    {
      // The caps, at the edge on both sides.
      ff::Store store((directory / "caps.sqlite").string()); ff::Playback p(store); p.tick(1000, 1000);
      p.command("playback.replace", {{"playlist", playlist("full", ff::max_playlist_items)}});
      check(p.desired() && p.document(p.state()["playlist"])["items"].size() == 10000, "10,000 items are accepted");
      check(refused(p, playlist("over", ff::max_playlist_items + 1), "At most 10000 items are allowed"), "10,001 items are refused");
      auto big = playlist("bytes", 2000, 15 * 1024 * 1024);
      check(big.dump().size() > 14 * 1024 * 1024 && big.dump().size() <= ff::max_playlist_bytes, "the test document is just under 16 MiB");
      p.command("playback.replace", {{"playlist", big}});
      check(p.document(p.state()["playlist"])["id"] == "bytes", "a document just under 16 MiB is accepted");
      check(refused(p, playlist("heavy", 2000, 17 * 1024 * 1024), "Playlist exceeds 16 MiB"), "a document over 16 MiB is refused");
      check(p.document(p.state()["playlist"])["id"] == "bytes", "a refused cast leaves the current playlist");
    }
    {
      // Selection, shuffle and loop reach every slot of a 10,000-item list.
      ff::Store store((directory / "select.sqlite").string()); ff::Playback p(store); p.tick(1000, 1000);
      p.command("playback.replace", {{"playlist", playlist("walk", 10000)}}); present(p);
      p.command("playback.select", {{"index", 4097}}); present(p);
      check(p.visible()->index == 4097 && p.visible()->item["id"] == "walk-4097", "a slot above 4,096 is selected");
      p.command("playback.select", {{"index", 9999}}); present(p);
      check(p.visible()->index == 9999, "the last slot is selected");
      bool out_of_range = false;
      try { p.command("playback.select", {{"index", 10000}}); }
      catch (const ff::Error& error) { out_of_range = error.code == "invalid_params"; }
      check(out_of_range, "an index past the end is refused");
      p.command("playback.mode", {{"loop", "playlist"}});
      p.tick(1000 + 61000, 1000 + 61000); // past the last item's 60 s duration
      check(p.desired() && p.desired()->index == 0, "the last slot loops to the first");
      p.command("playback.mode", {{"shuffle", true}});
      const auto order = p.state()["order"].get<std::vector<int>>();
      std::vector<bool> seen(10000, false);
      for (int index : order) seen[static_cast<size_t>(index)] = true;
      check(order.size() == 10000 && std::all_of(seen.begin(), seen.end(), [](bool hit) { return hit; }), "a shuffle visits all 10,000 slots");
    }
    {
      // The saved layout. A document a released player accepts stays in the
      // row it reads; a larger one moves to the reference layout, where a
      // state change writes only the small state.
      const auto file = (directory / "layout.sqlite").string();
      const auto small = playlist("small", 3);
      const auto large = playlist("large", 6000, 3 * 1024 * 1024);
      std::string released_row, large_digest;
      {
        ff::Store store(file); ff::Playback p(store); p.tick(1000, 1000);
        p.command("playback.replace", {{"playlist", small}}); present(p);
        released_row = text_of(file, "SELECT document FROM state WHERE id=1");
        check(ff::Json::parse(released_row)["playlist"] == small && text_of(file, "SELECT count(*) FROM state_refs") == "0",
              "a small playlist is saved in the released layout only");
        p.command("playback.replace", {{"playlist", large}}); present(p);
        large_digest = ff::sha256_hex(large.dump());
        check(text_of(file, "SELECT document FROM state WHERE id=1") == released_row, "the row a released player reads is left as it was");
        const auto refs = ff::Json::parse(text_of(file, "SELECT document FROM state_refs WHERE id=1"));
        check(refs["playlist"] == ff::Json{{"ref", large_digest}}, "the reference layout names the document by digest");
        check(text_of(file, "SELECT body FROM documents WHERE digest='" + large_digest + "'") == large.dump() &&
                  text_of(file, "SELECT count(*) FROM documents") == "1", "the document is stored once, as its compact JSON");
        const auto document_row = text_of(file, "SELECT rowid FROM documents");
        p.command("playback.select", {{"index", 5000}}); present(p);
        p.command("playback.pause", {{"paused", true}});
        const auto after = text_of(file, "SELECT document FROM state_refs WHERE id=1");
        check(after.size() < 256 * 1024 && ff::Json::parse(after)["index"] == 5000 && ff::Json::parse(after)["paused"] == true,
              "a state change rewrites only the small state row");
        check(text_of(file, "SELECT rowid FROM documents") == document_row && text_of(file, "SELECT count(*) FROM documents") == "1",
              "a state change does not rewrite the document");
      }
      {
        ff::Store store(file); ff::Playback p(store); p.tick(1000, 1000);
        check(p.desired() && p.desired()->index == 5000 && p.document(p.state()["playlist"]) == large && p.state()["paused"] == true,
              "a restart restores the large playlist and its position");
        // Back to a small playlist: the released layout again, nothing left behind.
        p.command("playback.replace", {{"playlist", small}});
        check(ff::Json::parse(text_of(file, "SELECT document FROM state WHERE id=1"))["playlist"] == small &&
                  text_of(file, "SELECT count(*) FROM state_refs") == "0" && text_of(file, "SELECT count(*) FROM documents") == "0",
              "a small playlist returns to the released layout and clears the reference layout");
        p.command("playback.replace", {{"playlist", large}});
      }
      {
        // Downgrade and upgrade. A released player ran and rewrote its row, so
        // that row is newer than the reference layout beside it.
        auto rewritten = ff::Json::parse(text_of(file, "SELECT document FROM state WHERE id=1"));
        rewritten["paused"] = true; rewritten["index"] = 2;
        sqlite3* db = nullptr; sqlite3_open(file.c_str(), &db);
        sqlite3_stmt* update = nullptr; sqlite3_prepare_v2(db, "UPDATE state SET document=? WHERE id=1", -1, &update, nullptr);
        const auto text = rewritten.dump();
        sqlite3_bind_text(update, 1, text.c_str(), static_cast<int>(text.size()), SQLITE_TRANSIENT);
        sqlite3_step(update); sqlite3_finalize(update); sqlite3_close(db);
        ff::Store store(file); ff::Playback p(store); p.tick(1000, 1000);
        check(p.document(p.state()["playlist"]) == small && p.state()["index"] == 2 && p.state()["paused"] == true,
              "a row a released player rewrote wins over the reference layout");
        check(text_of(file, "SELECT count(*) FROM state_refs") == "0" && text_of(file, "SELECT count(*) FROM documents") == "0",
              "the superseded reference layout is removed");
      }
    }
    {
      // A stored document that does not match its digest is corruption, not a playlist.
      const auto file = (directory / "corrupt.sqlite").string();
      {
        ff::Store store(file); ff::Playback p(store); p.tick(1000, 1000);
        p.command("playback.replace", {{"playlist", playlist("large", 6000, 3 * 1024 * 1024)}});
      }
      run_sql(file, "UPDATE documents SET body='{\"items\":[]}'");
      bool corrupt = false;
      try { ff::Store store(file); ff::Playback p(store); }
      catch (const ff::Error& error) { corrupt = error.code == "storage_corrupt"; }
      check(corrupt, "a stored document that does not match its digest is refused");
      run_sql(file, "DELETE FROM documents");
      corrupt = false;
      try { ff::Store store(file); ff::Playback p(store); }
      catch (const ff::Error& error) { corrupt = error.code == "storage_corrupt"; }
      check(corrupt, "a reference to a document that is not stored is refused");
    }
    {
      // Many items, few bytes: over a released player's item count, so it
      // must not land in the row that player reads.
      const auto file = (directory / "items.sqlite").string();
      ff::Store store(file); ff::Playback p(store); p.tick(1000, 1000);
      const auto many = playlist("many", 5000);
      check(many.dump().size() < ff::released_playlist_bytes, "the test document is under 1 MiB");
      p.command("playback.replace", {{"playlist", many}});
      check(text_of(file, "SELECT count(*) FROM state") == "0" && text_of(file, "SELECT count(*) FROM state_refs") == "1",
            "more than 4,096 items use the reference layout whatever their size");
    }
    {
      // hello reports the caps and the frame; a version 1 connection, whose
      // snapshots carry whole documents, keeps the released caps.
      ff::Store store((directory / "wire.sqlite").string()); ff::Playback p(store); p.tick(1000, 1000);
      ff::Protocol wire(p);
      ff::Connection modern; auto greeting = hello(wire, modern, {2, 1})["result"];
      check(greeting["limits"] == ff::Json{{"playlistItems", 10000}, {"playlistBytes", 16777216}} && greeting["maxFrameBytes"] == 25165824,
            "hello reports the playlist caps and a 24 MiB frame");
      ff::Connection old; hello(wire, old, {1});
      const auto large = playlist("large", 6000, 3 * 1024 * 1024);
      const auto refused_old = cast(wire, old, p, large, "old-large");
      check(refused_old["error"]["code"] == "playlist_invalid" && p.state()["playlist"].is_null(),
            "a version 1 connection cannot cast a playlist over the released caps");
      check(cast(wire, old, p, playlist("small", 3), "old-small").contains("result"), "a version 1 connection still casts a small playlist");
      check(cast(wire, modern, p, large, "new-large").contains("result") && p.document(p.state()["playlist"]) == large,
            "a version 2 connection casts the large playlist");
      const auto too_many = ff::Json::array();
      ff::Json refresh = too_many;
      for (int i = 0; i < 5000; ++i) refresh.push_back({{"id", "r" + std::to_string(i)}, {"source", "https://example.org/r" + std::to_string(i)}});
      const ff::Json update = {{"v", 1}, {"id", "upd"}, {"method", "playback.update"}, {"params", {{"items", refresh}}},
                               {"instance", p.instance()}, {"generation", p.generation()}, {"deadlineMs", ff::wall_ms() + 20000}, {"key", "old-update"}};
      check(wire.receive(old, update)["error"]["code"] == "playlist_invalid" && p.document(p.state()["playlist"]) == large,
            "a version 1 connection cannot refresh a playlist past the released caps");
      const auto digest = ff::sha256_hex(large.dump());
      const auto fetched = wire.receive(modern, {{"v", 1}, {"id", "get"}, {"method", "playlist.get"}, {"params", {{"digest", digest}}}, {"deadlineMs", ff::wall_ms() + 20000}});
      check(fetched["result"]["playlist"] == large && ff::frame(fetched).size() > 2 * 1024 * 1024, "playlist.get returns the large document in one frame");
    }
    {
      // A superseded document is handed to the host's disposer, not freed on
      // the loop, and only once nothing shows it any more.
      ff::Store store((directory / "dispose.sqlite").string()); ff::Playback p(store); p.tick(1000, 1000);
      std::vector<std::string> disposed;
      p.set_document_disposer([&](std::vector<ff::DocumentPtr> unshared) { for (const auto& document : unshared) disposed.push_back(document->digest); });
      const auto first = playlist("first", 3), second = playlist("second", 3);
      p.command("playback.replace", {{"playlist", first}}); present(p);
      p.command("playback.replace", {{"playlist", second}});
      p.tick(1100, 1100);
      check(disposed.empty() && p.visible() && p.visible()->playlist() == first, "a document still on screen is not disposed of");
      present(p); p.tick(1200, 1200);
      check(disposed == std::vector<std::string>{ff::sha256_hex(first.dump())}, "a superseded document goes to the disposer once nothing shows it");
    }
    {
      // A version 1 reader (the released watchdog) gets documents inline while
      // they fit its 4 MiB frame, and the reference form once they would not:
      // never a reply it refuses (feral-file#3597, found on an FF1).
      ff::Store store((directory / "v1-status.sqlite").string()); ff::Playback p(store); p.tick(1000, 1000);
      ff::Protocol wire(p);
      ff::Connection watchdog; hello(wire, watchdog, {1});
      const auto ask = [&](const char* method) {
        return wire.receive(watchdog, {{"v", 1}, {"id", "watchdog"}, {"method", method}, {"params", ff::Json::object()}, {"deadlineMs", ff::wall_ms() + 20000}});
      };
      p.command("playback.replace", {{"playlist", playlist("small", 3)}}); present(p);
      check(ask("health.get")["result"]["playlist"]["id"] == "small", "a small playlist stays inline for version 1");
      const auto large = playlist("large", 6000, 3 * 1024 * 1024);
      p.command("playback.replace", {{"playlist", large}}); present(p);
      for (const char* method : {"health.get", "state.get"}) {
        const auto reply = ask(method);
        check(reply.contains("result") && !reply["result"].contains("playlist") && reply["result"]["playlistRef"]["itemCount"] == 6000 &&
                  ff::frame(reply).size() < 4 * 1024 * 1024 && reply["result"]["host"] == "responsive",
              "a version 1 status over 4 MiB is sent with references and fits the released frame");
      }
      // Within the released caps the inline form is kept whenever the whole
      // reply fits 4 MiB, even with documents in several places (PR #547
      // review): a released version 1 controld refuses the reference form.
      p.command("playback.replace", {{"playlist", playlist("near", 900, 900 * 1024)}}); present(p);
      p.command("schedule.set", {{"playlist", playlist("later", 900, 900 * 1024)}, {"atMs", 9000000000000}});
      const auto near = ask("state.get");
      check(near["result"]["playlist"]["id"] == "near" && near["result"]["presentedPlaylist"]["id"] == "near" &&
                near["result"]["schedule"]["playlist"]["id"] == "later" && !near["result"].contains("playlistRef") &&
                ff::frame(near).size() > 2 * 1024 * 1024 && ff::frame(near).size() < 4 * 1024 * 1024,
            "a version 1 snapshot that fits 4 MiB stays inline, documents in three places included");
      p.command("schedule.set", {{"clear", true}});
      p.command("playback.replace", {{"playlist", large}}); present(p);
      ff::Connection again;
      const auto greeting = hello(wire, again, {1});
      check(ff::frame(greeting).size() < 4 * 1024 * 1024 && greeting["result"]["snapshot"].contains("playlistRef"),
            "a version 1 hello stays readable too");
    }
    std::filesystem::remove_all(directory);
    std::cout << "large playlist checks: " << checks << "\n";
    return 0;
  } catch (const std::exception& error) {
    std::filesystem::remove_all(directory);
    std::cerr << "large playlist test failed after " << checks << " checks: " << error.what() << "\n";
    return 1;
  }
}
