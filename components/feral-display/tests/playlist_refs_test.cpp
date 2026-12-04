// Protocol version 2 (feral-file/feral-file#3597, step 1): a snapshot names its
// playlists by digest instead of carrying them, and playlist.get returns one.
#include "ff/protocol.hpp"
#include "ff/sha256.hpp"
#include <filesystem>
#include <iostream>
#include <sqlite3.h>
#include <vector>

namespace {
int checks = 0;
void check(bool ok, const char* why) { ++checks; if (!ok) throw std::runtime_error(why); }
ff::Json item(const std::string& id) {
  return {{"id", id}, {"source", "https://example.org/" + id}, {"duration", 60}};
}
ff::Json playlist(const std::string& id, std::initializer_list<const char*> items) {
  ff::Json list = {{"id", id}, {"title", "Reference test"}, {"items", ff::Json::array()}};
  for (auto name : items) list["items"].push_back(item(name));
  return list;
}
std::string digest(const ff::Json& document) { return ff::sha256_hex(document.dump()); }
void present(ff::Playback& p) { auto id = p.desired()->id; p.committed(id); p.presented(id); }
ff::Json hello(ff::Protocol& wire, ff::Connection& c, const ff::Json& versions) {
  return wire.receive(c, {{"v", 1}, {"id", "hello"}, {"method", "hello"}, {"params", {{"client", "test"}, {"versions", versions}}}});
}
ff::Json query(ff::Protocol& wire, ff::Connection& c, const char* method, ff::Json params = ff::Json::object()) {
  return wire.receive(c, {{"v", 1}, {"id", "q"}, {"method", method}, {"params", std::move(params)}, {"deadlineMs", ff::wall_ms() + 1000}});
}
bool carries_documents(const ff::Json& snapshot) {
  return snapshot.contains("playlist") || snapshot.contains("presentedPlaylist");
}
bool carries_references(const ff::Json& snapshot) {
  return snapshot.contains("playlistRef") || snapshot.contains("presentedPlaylistRef");
}
}

int main() {
  auto directory = std::filesystem::temp_directory_path() / ("ff-refs-" + ff::uuid());
  std::filesystem::create_directory(directory);
  try {
    // FIPS 180-4 vectors, plus the lengths around the one- and two-block
    // padding boundary (55, 56, 63, 64, 65 bytes).
    check(ff::sha256_hex("") == "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", "SHA-256 of nothing");
    check(ff::sha256_hex("abc") == "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", "SHA-256 of abc");
    check(ff::sha256_hex("abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq") ==
              "248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1", "SHA-256 two-block vector");
    const std::pair<size_t, const char*> padded[] = {
        {55, "9f4390f8d30c2dd92ec9f095b65e2b9ae9b0a925a5258e241c9f1e910f734318"},
        {56, "b35439a4ac6f0948b6d6f9e3c6af0f5f590ce20f1bde7090ef7970686ec6738a"},
        {63, "7d3e74a05d7db15bce4ad9ec0658ea98e3f06eeecf16b4c6fff2da457ddc2f34"},
        {64, "ffe054fe7ae0cb6dc65c3af9b61d5209f439851db43d0ba5997337df154668eb"},
        {65, "635361c48bb9eab14198e76ea8ab7f1a41685d6ad62aa9146d301d4f17eb0ae0"},
        {1000, "41edece42d63e8d9bf515a9ba6932e1c20cbc9f5a5d134645adb5db1b9737ea3"}};
    for (const auto& [length, expected] : padded)
      check(ff::sha256_hex(std::string(length, 'a')) == expected, "SHA-256 padding boundary");

    const auto first = playlist("first", {"a", "b", "c"});
    const auto second = playlist("second", {"x", "y"});
    const auto path = (directory / "state.sqlite").string();
    {
      ff::Store store(path); ff::Playback p(store); p.tick(1000, 1000);
      ff::Protocol wire(p);
      ff::Connection v1, v2;

      // Negotiation: the highest common version; a caller that lists only 1
      // (every released controld) keeps the version 1 protocol unchanged.
      auto old_hello = hello(wire, v1, {1});
      check(old_hello["result"]["version"] == 1 && v1.version == 1, "A version 1 caller negotiates version 1");
      auto new_hello = hello(wire, v2, {2, 1});
      check(new_hello["result"]["version"] == 2 && v2.version == 2, "A caller listing 2 negotiates version 2");
      { ff::Connection only2; check(hello(wire, only2, {2})["result"]["version"] == 2, "Version 2 alone is accepted"); }
      { ff::Connection future; check(hello(wire, future, {7, 2, 1})["result"]["version"] == 2, "Unknown versions are skipped"); }
      { ff::Connection none; check(hello(wire, none, {3})["error"]["code"] == "version_mismatch" && !none.negotiated, "No common version is refused"); }
      check(!carries_references(old_hello["result"]["snapshot"]) && old_hello["result"]["snapshot"].contains("playlist"),
            "A version 1 hello carries documents");
      check(!carries_documents(new_hello["result"]["snapshot"]) && new_hello["result"]["snapshot"]["playlistRef"].is_null(),
            "A version 2 hello carries references, null with no playlist");

      p.command("playback.replace", {{"playlist", first}, {"index", 1}});
      auto loading = query(wire, v2, "state.get")["result"];
      check(!carries_documents(loading), "A version 2 state.get carries no document");
      const auto& ref = loading["playlistRef"];
      check(ref["digest"] == digest(first) && ref["id"] == "first" && ref["itemCount"] == 3 &&
                ref["bytes"] == first.dump().size(), "A reference names the admitted document");
      check(loading["presentedPlaylistRef"].is_null(), "Nothing is presented while the first work loads");
      check(loading["selected"]["item"]["id"] == "b", "The current item still travels in the snapshot");
      check(query(wire, v1, "state.get")["result"]["playlist"] == first && !carries_references(query(wire, v1, "health.get")["result"]),
            "A version 1 connection still receives documents");
      check(query(wire, v2, "state.get", {{"form", "refs"}})["error"]["code"] == "invalid_params", "state.get takes no params");

      present(p);
      auto shown = query(wire, v2, "state.get")["result"];
      check(shown["presentedPlaylistRef"] == shown["playlistRef"], "The presented occurrence shares the cast's identity");

      // playlist.get: version 2 only, a read (no instance, generation or key).
      auto got = query(wire, v2, "playlist.get", {{"digest", digest(first)}});
      check(got["result"]["digest"] == digest(first) && got["result"]["playlist"] == first, "playlist.get returns the named document");
      check(got["result"]["digest"] == digest(got["result"]["playlist"]), "The returned document hashes to its digest");
      check(query(wire, v1, "playlist.get", {{"digest", digest(first)}})["error"]["code"] == "unsupported",
            "playlist.get is not part of version 1");
      check(query(wire, v2, "playlist.get", {{"digest", std::string(64, '0')}})["error"]["code"] == "unknown_playlist",
            "An unheld digest is unknown_playlist");
      check(query(wire, v2, "playlist.get")["error"]["code"] == "invalid_params" &&
                query(wire, v2, "playlist.get", {{"digest", digest(first)}, {"extra", 1}})["error"]["code"] == "invalid_params",
            "playlist.get takes exactly a digest");

      // A state change that touches no document keeps every identity.
      p.command("playback.mode", {{"loop", "one"}});
      p.command("playback.select", {{"index", 2}});
      check(query(wire, v2, "state.get")["result"]["playlistRef"] == ref, "Unrelated state changes keep the digest");

      // A new cast: the outgoing work is still on screen with the old
      // document while the new one loads. Both references resolve.
      p.command("playback.replace", {{"playlist", second}});
      auto swapping = query(wire, v2, "state.get")["result"];
      check(swapping["playlistRef"]["digest"] == digest(second) && swapping["presentedPlaylistRef"]["digest"] == digest(first),
            "A new cast changes the selected reference and keeps the presented one");
      check(query(wire, v2, "playlist.get", {{"digest", digest(first)}})["result"]["playlist"] == first &&
                query(wire, v2, "playlist.get", {{"digest", digest(second)}})["result"]["playlist"] == second,
            "Both held documents can be fetched");
      present(p);
      check(query(wire, v2, "playlist.get", {{"digest", digest(first)}})["error"]["code"] == "unknown_playlist",
            "A document no longer held is not served");

      // A source refresh replaces the document; the occurrence's identity follows.
      auto refreshed = second; refreshed["items"] = ff::Json::array({item("x"), item("y"), item("z")});
      p.command("playback.update", {{"items", refreshed["items"]}});
      auto after_refresh = query(wire, v2, "state.get")["result"];
      check(after_refresh["playlistRef"]["digest"] == digest(p.document(p.state()["playlist"])) &&
                after_refresh["playlistRef"]["itemCount"] == 3 &&
                after_refresh["presentedPlaylistRef"]["digest"] == digest(p.visible()->playlist()),
            "A refresh updates the references to the document now held");

      // Events: complete snapshots in the connection's form.
      ff::Connection watcher; hello(wire, watcher, {2, 1});
      auto subscribed = query(wire, watcher, "state.subscribe")["result"];
      check(!carries_documents(subscribed["snapshot"]) && subscribed["cursor"] == p.revision(), "A version 2 subscription starts with references");
      ff::Connection old_watcher; hello(wire, old_watcher, {1}); query(wire, old_watcher, "state.subscribe");
      p.command("playback.mode", {{"loop", "playlist"}});
      auto event = wire.event(watcher); auto old_event = wire.event(old_watcher);
      check(event && !carries_documents((*event)["snapshot"]) && (*event)["snapshot"]["playlistRef"]["digest"] == digest(p.document(p.state()["playlist"])),
            "A version 2 event carries references");
      check(old_event && (*old_event)["snapshot"]["playlist"] == p.document(p.state()["playlist"]), "A version 1 event still carries documents");

      // A scheduled cast holds a third document.
      const auto later = playlist("later", {"s"});
      p.command("schedule.set", {{"playlist", later}, {"atMs", ff::wall_ms() + 3600000}});
      auto scheduled = query(wire, v2, "state.get")["result"]["schedule"];
      check(!scheduled.contains("playlist") && scheduled["playlistRef"]["digest"] == digest(later) && scheduled.contains("atMs"),
            "A version 2 schedule names its playlist by reference");
      check(query(wire, v2, "playlist.get", {{"digest", digest(later)}})["result"]["playlist"] == later, "The scheduled document can be fetched");
      check(query(wire, v1, "state.get")["result"]["schedule"]["playlist"] == later, "A version 1 schedule still carries its document");
    }
    {
      // Restart: identities are rebuilt from the stored state, unchanged.
      ff::Store store(path); ff::Playback p(store); p.tick(1000, 1000);
      ff::Protocol wire(p); ff::Connection c; auto restarted = hello(wire, c, {2, 1})["result"]["snapshot"];
      check(restarted["playlistRef"]["digest"] == digest(p.document(p.state()["playlist"])) && restarted["playlistRef"]["itemCount"] == 3,
            "A restart reports the same digest for the same document");
      check(query(wire, c, "playlist.get", {{"digest", restarted["playlistRef"]["digest"]}})["result"]["playlist"] == p.document(p.state()["playlist"]),
            "A restarted player serves its restored document");
    }
    {
      // Every reference a snapshot names must resolve, and playlist.get must
      // return bytes that hash to it. Checked after each scenario below.
      const auto consistent = [](ff::Protocol& wire, ff::Connection& c, const char* why) {
        auto s = query(wire, c, "state.get")["result"];
        std::vector<ff::Json> refs = {s["playlistRef"], s["presentedPlaylistRef"]};
        if (s["waitingSource"].is_object()) refs.push_back(s["waitingSource"]["playlistRef"]);
        if (s["schedule"].is_object()) refs.push_back(s["schedule"]["playlistRef"]);
        for (const auto& ref : refs) {
          if (ref.is_null()) continue;
          auto got = query(wire, c, "playlist.get", {{"digest", ref["digest"]}});
          check(got.contains("result") && ref["digest"] == digest(got["result"]["playlist"]) &&
                    got["result"]["playlist"].dump().size() == ref["bytes"], why);
        }
      };

      // A cast that changes only a number's form (60 vs 60.0, 0 vs -0.0)
      // serializes differently, so it must get a new digest. nlohmann's ==
      // calls these equal; the digest must not.
      ff::Store store((directory / "numbers.sqlite").string()); ff::Playback p(store); p.tick(1000, 1000);
      ff::Protocol wire(p); ff::Connection c; hello(wire, c, {2, 1});
      auto integral = playlist("numbers", {"a", "b"});
      auto floating = integral; floating["items"][0]["duration"] = 60.0;
      check(integral == floating && integral.dump() != floating.dump(), "Precondition: equal values, different bytes");
      p.command("playback.replace", {{"playlist", integral}});
      consistent(wire, c, "Integer durations resolve");
      p.command("playback.replace", {{"playlist", floating}});
      check(query(wire, c, "state.get")["result"]["playlistRef"]["digest"] == digest(floating), "A float-only change rehashes");
      consistent(wire, c, "A float-only change still resolves");
      auto negative = floating; negative["items"][1]["duration"] = -0.0;
      auto positive = floating; positive["items"][1]["duration"] = 0.0;
      p.command("playback.replace", {{"playlist", positive}});
      p.command("playback.replace", {{"playlist", negative}});
      check(query(wire, c, "state.get")["result"]["playlistRef"]["digest"] == digest(negative), "A sign-of-zero change rehashes");
      consistent(wire, c, "A sign-of-zero change still resolves");
      // The same change through a source refresh, where the occurrences are
      // rehashed separately: both references must agree.
      present(p);
      p.command("playback.update", {{"items", positive["items"]}});
      auto refreshed = query(wire, c, "state.get")["result"];
      check(refreshed["playlistRef"]["digest"] == refreshed["presentedPlaylistRef"]["digest"],
            "A refresh that only changes a number's form keeps both references in step");
      consistent(wire, c, "A float-only refresh still resolves");
    }
    {
      // A deferred refresh: the on-screen occurrence keeps its document until
      // the slot ends, while state already holds the pending one.
      ff::Store store((directory / "deferred.sqlite").string()); ff::Playback p(store); p.tick(1000, 1000);
      ff::Protocol wire(p); ff::Connection c; hello(wire, c, {2, 1});
      const auto original = playlist("deferred", {"a", "b", "c"});
      p.command("playback.replace", {{"playlist", original}, {"index", 1}}); present(p);
      auto receipt = p.command("playback.update", {{"items", ff::Json::array({item("replacement")})}});
      check(receipt["outcome"] == "accepted" && !p.snapshot()["pendingUpdate"].is_null(), "Removing the current work defers the refresh");
      auto pending = query(wire, c, "state.get")["result"];
      check(pending["presentedPlaylistRef"]["digest"] == digest(original) && pending["playlistRef"]["digest"] == digest(original),
            "Until the boundary both references name the document on screen");
      p.tick(70000, 70000);
      auto applied = query(wire, c, "state.get")["result"];
      check(applied["playlistRef"]["itemCount"] == 1 && applied["playlistRef"]["digest"] == digest(p.document(p.state()["playlist"])),
            "At the boundary the selected reference names the refreshed document");
      check(applied["presentedPlaylistRef"]["digest"] == digest(original),
            "The outgoing occurrence still names its own document until the new one presents");
      check(query(wire, c, "playlist.get", {{"digest", digest(original)}})["result"]["playlist"] == original,
            "The outgoing document is still served");
    }
    {
      // A timed cast whose current work is retired before activation: nothing
      // is selected, and the plan is reported as the waiting source.
      ff::Store store((directory / "waiting.sqlite").string()); ff::Playback p(store);
      p.tick(1, 3000); p.system_boot("first");
      ff::Protocol wire(p); ff::Connection c; hello(wire, c, {2, 1});
      auto source = playlist("timed", {"a", "b"});
      p.command("playback.replace", {{"playlist", source}, {"activationTimes", {2000, 3000}}, {"boot", true}});
      present(p);
      auto replacement = item("later");
      p.command("playback.update", {{"items", {replacement}}, {"activationTimes", {5000}}, {"retireBlockedCurrent", true}});
      check(!p.visible() && !p.desired(), "The retired plan leaves nothing selected");
      auto waiting = query(wire, c, "state.get")["result"]["waitingSource"];
      check(waiting.is_object() && !waiting.contains("playlist") && waiting["playlistRef"]["itemCount"] == 1, "The waiting source is a reference");
      auto got = query(wire, c, "playlist.get", {{"digest", waiting["playlistRef"]["digest"]}});
      check(got.contains("result") && got["result"]["playlist"]["items"][0]["id"] == "later", "The waiting plan's document is served");
      ff::Connection old; hello(wire, old, {1});
      check(query(wire, old, "state.get")["result"]["waitingSource"]["playlist"]["items"][0]["id"] == "later",
            "A version 1 waiting source still carries its document");
    }
    {
      // Documents are held once, outside the state (feral-file#3597, step 3).
      // A state change shares the document; it never copies or rewrites it.
      const auto file = (directory / "shared.sqlite").string();
      const auto list = playlist("shared", {"a", "b", "c"});
      const auto saved_row = [&] {
        sqlite3* db = nullptr; sqlite3_open(file.c_str(), &db);
        sqlite3_stmt* row = nullptr; sqlite3_prepare_v2(db, "SELECT document FROM state WHERE id=1", -1, &row, nullptr);
        std::string text; if (sqlite3_step(row) == SQLITE_ROW) text = reinterpret_cast<const char*>(sqlite3_column_text(row, 0));
        sqlite3_finalize(row); sqlite3_close(db); return text;
      };
      {
        ff::Store store(file); ff::Playback p(store); p.tick(1000, 1000);
        p.command("playback.replace", {{"playlist", list}, {"boot", true}}); present(p);
        check(ff::Documents::is_reference(p.state()["playlist"]) && p.state()["boot"]["playlist"] == p.state()["playlist"],
              "The state and the boot entry hold one reference, not two documents");
        check(p.document(p.state()["playlist"]) == list, "The reference resolves to the document");
        const auto held = p.playlist_for(digest(list));
        check(held && p.desired()->document.get() == held.get() && p.visible()->document.get() == held.get(),
              "The occurrences share the state's document");
        p.command("playback.select", {{"index", 2}}); present(p);
        p.command("playback.pause", {{"paused", true}});
        check(p.playlist_for(digest(list)).get() == held.get() && p.desired()->document.get() == held.get(),
              "A state change keeps the same document object");
        p.command("playback.update", {{"items", list["items"]}});
        check(p.desired()->document.get() == held.get() && p.visible()->document.get() == held.get() &&
                  p.playlist_for(digest(list)).get() == held.get(),
              "An identical refresh keeps the one held document");
        // The saved layout is unchanged: compact JSON with documents inline,
        // which a released player reads.
        const auto row = saved_row();
        const auto parsed = ff::Json::parse(row);
        check(parsed.dump() == row, "The saved state is canonical compact JSON");
        check(parsed["playlist"] == list && parsed["boot"]["playlist"] == list && parsed["index"] == 2 && parsed["paused"] == true,
              "The saved state carries its documents inline");
        bool refused = false;
        try { p.command("playback.replace", {{"playlist", {{"ref", digest(list)}}}}); }
        catch (const ff::Error& error) { refused = error.code == "playlist_invalid"; }
        check(refused, "A caller cannot cast a reference in place of a document");
        const auto other = playlist("other", {"x"});
        p.command("playback.replace", {{"playlist", other}});
        check(p.visible() && p.visible()->document.get() == held.get() && p.playlist_for(digest(list)),
              "The work still on screen keeps its document after a new cast");
        check(ff::Json::parse(saved_row())["boot"]["playlist"] == list, "The boot entry keeps its own document across a cast");
      }
      {
        // A state saved by a released player (documents inline) loads as is.
        ff::Store store(file); ff::Playback p(store); p.tick(1000, 1000);
        check(ff::Documents::is_reference(p.state()["playlist"]) && p.document(p.state()["playlist"])["id"] == "other" &&
                  p.document(p.state()["boot"]["playlist"]) == list,
              "A saved state's documents are interned on load");
        check(p.desired() && p.desired()->document.get() == p.playlist_for(p.desired()->document->digest).get(),
              "A restored occurrence shares the loaded document");
      }
    }
    {
      // A superseded document is dropped even when two slots shared it: the
      // boot entry follows the refresh, so nothing names the old one.
      ff::Store store((directory / "superseded.sqlite").string()); ff::Playback p(store); p.tick(1000, 1000);
      const auto before = playlist("boot-cast", {"a", "b"});
      p.command("playback.replace", {{"playlist", before}, {"boot", true}}); present(p);
      p.command("playback.update", {{"items", {item("a"), item("c")}}});
      check(p.state()["boot"]["playlist"] == p.state()["playlist"], "The boot entry follows the refresh");
      p.tick(1100, 1100);
      check(!p.playlist_for(digest(before)), "A superseded document shared by two slots is dropped");
    }
    {
      // The saved row is the state with every document inline, in every slot
      // at once: current playlist, boot, schedule, timed plan and a pending
      // refresh.
      const auto file = (directory / "slots.sqlite").string();
      ff::Store store(file); ff::Playback p(store); p.tick(1000, 1000);
      p.command("playback.replace", {{"playlist", playlist("timed", {"a", "b"})}, {"activationTimes", {nullptr, 900}}, {"boot", true}}); present(p);
      p.command("schedule.set", {{"playlist", playlist("later", {"s"})}, {"atMs", 9000000}});
      p.command("playback.update", {{"items", {item("n")}}, {"activationTimes", {nullptr}}});
      ff::Json inline_state = p.state();
      size_t documents = 0;
      const auto inline_slot = [&](ff::Json& slot) { if (ff::Documents::is_reference(slot)) { slot = p.document(slot); ++documents; } };
      inline_slot(inline_state["playlist"]);
      for (auto key : {"cohortPlan", "pendingUpdate", "boot", "schedule"})
        if (inline_state[key].is_object() && inline_state[key].contains("playlist")) inline_slot(inline_state[key]["playlist"]);
      sqlite3* db = nullptr; sqlite3_open(file.c_str(), &db);
      sqlite3_stmt* row = nullptr; sqlite3_prepare_v2(db, "SELECT document FROM state WHERE id=1", -1, &row, nullptr);
      std::string saved; if (sqlite3_step(row) == SQLITE_ROW) saved = reinterpret_cast<const char*>(sqlite3_column_text(row, 0));
      sqlite3_finalize(row); sqlite3_close(db);
      check(documents >= 4, "The state holds documents in at least four slots");
      check(saved == inline_state.dump(), "The saved row equals the state serialized with every document inline");
    }
    std::filesystem::remove_all(directory);
    std::cout << "playlist reference checks: " << checks << "\n";
    return 0;
  } catch (const std::exception& error) {
    std::filesystem::remove_all(directory);
    std::cerr << "playlist reference test failed after " << checks << " checks: " << error.what() << "\n";
    return 1;
  }
}
