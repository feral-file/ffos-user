#include "ff/server.hpp"
#include "ff/sha256.hpp"
#include <arpa/inet.h>
#include <filesystem>
#include <cstring>
#include <iostream>
#include <fcntl.h>
#include <poll.h>
#include <fstream>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/un.h>
#include <unistd.h>
#include <functional>
#include <thread>
#include <vector>

namespace {
void check(bool value,const char* message){if(!value)throw std::runtime_error(message);}
int connect_to(const std::string& path){
  int fd=socket(AF_UNIX,SOCK_STREAM,0);check(fd>=0,"create client socket");
  sockaddr_un address{};address.sun_family=AF_UNIX;std::memcpy(address.sun_path,path.c_str(),path.size()+1);
  check(connect(fd,reinterpret_cast<sockaddr*>(&address),sizeof(address))==0,"connect client");return fd;
}

ff::Json receive_result(int fd) {
  uint32_t wire_size = 0;
  check(recv(fd, &wire_size, sizeof wire_size, MSG_WAITALL) == sizeof wire_size, "reply header during swap");
  const size_t size = ntohl(wire_size);
  check(size > 0 && size <= ff::max_frame, "reply length");
  std::string body(size, '\0');
  check(recv(fd, body.data(), size, MSG_WAITALL) == static_cast<ssize_t>(size), "reply body during swap");
  return ff::parse(body).at("result");
}

// Reads `count` reply frames, calling `pass` between non-blocking reads so
// the server keeps running in this thread. Gives up after 5,000 passes.
std::vector<ff::Json> read_frames(int fd, size_t count, const std::function<void()>& pass) {
  std::vector<ff::Json> frames; std::string data; char chunk[65536];
  for (int tries = 0; frames.size() < count && tries < 5000; ++tries) {
    pass();
    for (;;) { auto n = recv(fd, chunk, sizeof chunk, MSG_DONTWAIT); if (n <= 0) break; data.append(chunk, static_cast<size_t>(n)); }
    while (data.size() >= 4) {
      const size_t size = (static_cast<unsigned char>(data[0]) << 24) | (static_cast<unsigned char>(data[1]) << 16) |
                          (static_cast<unsigned char>(data[2]) << 8) | static_cast<unsigned char>(data[3]);
      if (data.size() < size + 4) break;
      frames.push_back(ff::parse(std::string_view(data).substr(4, size))); data.erase(0, size + 4);
    }
    std::this_thread::sleep_for(std::chrono::microseconds(200));
  }
  return frames;
}

void send_request(int fd, const ff::Json& request) {
  const auto wire = ff::frame(request);
  check(send(fd, wire.data(), wire.size(), 0) == static_cast<ssize_t>(wire.size()), "send request");
}

void check_slow_swap(ff::Server& server, ff::Playback& playback, const std::string& path) {
  using namespace std::chrono_literals;
  ff::Json items = {{{"id", "first"}, {"source", "https://example.org/a"}},
                    {{"id", "next"}, {"source", "https://example.org/b"}, {"duration",1}}};
  playback.command("playback.replace", {{"playlist", {{"items", items}}}});
  const int fd = connect_to(path);
  timeval timeout{1, 0};
  check(setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &timeout, sizeof timeout) == 0, "set socket deadline");
  ff::SwapControl control(server, playback, 500ms);
  control.poll();
  ff::Json hello = {{"v",1},{"id","hello"},{"method","hello"},{"params",{{"client","test"},{"versions",{1}}}}};
  ff::Json health = {{"v",1},{"id","health"},{"method","health.get"},{"deadlineMs",ff::wall_ms()+5000}};
  ff::Json snapshot;
  check(control.submit([&] {
    send_request(fd, hello);
    const auto initial = receive_result(fd).at("snapshot");
    send_request(fd, health);
    snapshot = receive_result(fd);
    check(snapshot.at("host") == "responsive" && snapshot.at("instance") == initial.at("instance"), "live health");
    auto signal = health;
    signal.update({{"id","thermal"},{"method","health.set"},{"params",{{"thermal",false}}},
                   {"key","no-change"},{"instance",snapshot.at("instance")},{"generation",snapshot.at("generation")}});
    send_request(fd, signal);
    receive_result(fd);
  }), "queries and repeated health signals preserve the in-flight frame");
  unsigned releases = 0;
  const auto frame_thread = std::this_thread::get_id();
  playback.set_input_handler([&](const ff::Json& event) {
    check(std::this_thread::get_id() == frame_thread && event.at("kind") == "releaseAll",
          "release is delivered on the renderer owner");
    ++releases;
  });
  check(!control.submit([&] {
    send_request(fd, {{"v",1},{"id","select"},{"method","playback.select"},{"params",{{"index",1}}},
                      {"instance",snapshot.at("instance")},{"generation",snapshot.at("generation")},
                      {"deadlineMs",ff::wall_ms()+5000},{"key","select-next"}});
    receive_result(fd);
    send_request(fd, health);
    check(receive_result(fd).at("selected").at("index") == 1, "selection visible before swap returns");
  }), "a superseded frame cannot be acknowledged");
  check(releases == 1, "release queued during selection was delivered");
  // Start the one-second artwork near its deadline. The graphics thread
  // stays inside submit while the control owner advances the playlist.
  const auto time = control.poll();
  playback.tick(time - 950, ff::wall_ms() - 950);
  const auto occurrence = playback.desired()->id;
  playback.committed(occurrence);
  playback.presented(occurrence);
  check(!control.submit([&] {
    std::this_thread::sleep_for(120ms);
    send_request(fd, health);
    check(receive_result(fd).at("selected").at("index") == 0, "playlist clock advances during swap");
  }), "a timer can supersede the frame");
  control.submit([&] {
    std::this_thread::sleep_for(550ms);
    send_request(fd, health);
    pollfd pending{fd, POLLIN, 0};
    check(::poll(&pending, 1, 100) == 0, "a permanently blocked swap loses watchdog liveness");
  });
  server.poll();
  check(receive_result(fd).at("selected").at("index") == 0, "frame loop regained ownership");
  playback.command("artworkPermissions.set", {{"localNetwork",true}});
  int observer = connect_to(path);
  check(setsockopt(observer, SOL_SOCKET, SO_RCVTIMEO, &timeout, sizeof timeout) == 0, "observer deadline");
  control.submit([&] {
    send_request(observer, hello);
    const auto state = receive_result(observer).at("snapshot");
    send_request(fd, {{"v",1},{"id","policy"},{"method","artworkPermissions.set"},{"params",{{"localNetwork",false}}},
                      {"instance",state.at("instance")},{"generation",state.at("generation")},
                      {"deadlineMs",ff::wall_ms()+5000},{"key","revoke"}});
    send_request(observer, health);
    check(receive_result(observer).at("artworkPermissions").at("localNetwork") == true,
          "grant is not reported revoked while old workers still have it");
    pollfd pending{fd, POLLIN, 0};
    check(::poll(&pending, 1, 50) == 0, "permission receipt waits for the frame owner");
  });
  control.poll();
  receive_result(fd);
  check(playback.global_policy().at("localNetwork") == false, "frame owner applies queued revocation");
  const auto selected = playback.desired()->id;
  const auto generation = playback.generation();
  playback.committed(selected);
  playback.presented(selected);
  control.submit([&] {
    send_request(fd, {{"v",1},{"id","retire"},{"method","playback.update"},
                      {"params",{{"items",ff::Json::array()},{"retireBlockedCurrent",true}}},
                      {"instance",snapshot.at("instance")},{"generation",generation},
                      {"deadlineMs",ff::wall_ms()+5000},{"key","retire-blocked"}});
    send_request(observer, health);
    check(receive_result(observer).at("presented").at("id") == selected, "retirement waits for frame owner");
  });
  control.poll();
  receive_result(fd);
  check(!playback.visible(), "frame owner retires the blocked work");
  playback.set_input_handler({});
  close(observer);
  close(fd);
}
}
int main(int argc,char** argv){
  auto directory=std::filesystem::temp_directory_path()/ ("ff-wire-"+ff::uuid());
  try{
    std::filesystem::create_directory(directory);chmod(directory.c_str(),0700);
    ff::Store store((directory/"state.sqlite").string());ff::Playback playback(store);ff::Protocol protocol(playback);
    int64_t now=1000;auto path=(directory/"socket").string();
    ff::Server server(path,protocol,[&]{return now;});
    check(argc==2,"shared fixture path required");std::ifstream fixture_file(argv[1]);auto fixtures=ff::Json::parse(fixture_file);
    for(const auto& fixture:fixtures["frames"]){
      auto hex=fixture["hex"].get<std::string>();std::string wire;
      for(size_t offset=0;offset<hex.size();offset+=2)wire.push_back(static_cast<char>(std::stoul(hex.substr(offset,2),nullptr,16)));
      int peer=connect_to(path);server.poll();check(send(peer,wire.data(),wire.size(),0)==static_cast<ssize_t>(wire.size()),"fixture send");server.poll();
      char reply[8192];auto size=recv(peer,reply,sizeof reply,MSG_DONTWAIT);
      if(fixture.contains("error"))check(size==0,"invalid shared framing fixture must close before allocation");
      else {
        check(size>4,"valid shared frame must reach request validation");
        check(ff::frame(ff::parse(fixture["body"].get<std::string>()))==wire,"C++ frame bytes match shared fixture");
      }
      close(peer);server.poll();
    }
    int slow=connect_to(path);server.poll();
    check(send(slow,"\0",1,0)==1,"send first framing byte");server.poll();
    now+=4999;check(send(slow,"\0",1,0)==1,"dribble next byte");server.poll();
    now+=1;server.poll();char buffer[8192];check(recv(slow,buffer,sizeof buffer,MSG_DONTWAIT)==0,"dribbling must not extend handshake deadline");close(slow);
    int good=connect_to(path);server.poll();
    auto hello=ff::frame({{"v",1},{"id","h"},{"method","hello"},{"params",{{"client","socket-test"},{"versions",{1}}}}});
    for(char byte:hello){check(send(good,&byte,1,0)==1,"fragmented send");server.poll();}
    check(recv(good,buffer,sizeof buffer,MSG_DONTWAIT)>4,"fragmented hello response");
    now+=60000;server.poll();check(recv(good,buffer,sizeof buffer,MSG_DONTWAIT)<0,"negotiated idle peer remains open");
    check(send(good,"\0",1,0)==1,"start incomplete post-negotiation frame");server.poll();
    now+=4000;check(send(good,"\0",1,0)==1,"dribble post-negotiation byte");server.poll();
    now+=1000;server.poll();check(recv(good,buffer,sizeof buffer,MSG_DONTWAIT)==0,"partial-frame deadline is absolute");close(good);
    int large=connect_to(path);server.poll();const char oversized[]={0x7f,0,0,0};
    check(send(large,oversized,sizeof oversized,0)==4,"oversized header send");server.poll();
    check(recv(large,buffer,sizeof buffer,MSG_DONTWAIT)==0,"oversized header closes before allocation");close(large);
    {
      // A frame already in the socket is read in one pass, not 16 KiB per
      // pass (feral-file#3597 step 3: intake was about 1 MB/s on a 60 Hz loop).
      // The request is refused after a full parse, so nothing changes.
      int bulk=connect_to(path);server.poll();
      int room=1<<20;setsockopt(bulk,SOL_SOCKET,SO_SNDBUF,&room,sizeof room);
      ff::Json padded={{"v",1},{"id","bulk"},{"method","state.get"},{"params",ff::Json::object()},{"pad",std::string(96*1024,'x')}};
      auto wire=ff::frame(padded);
      check(send(bulk,wire.data(),wire.size(),MSG_DONTWAIT)==static_cast<ssize_t>(wire.size()),"bulk frame fits the socket buffer");
      server.poll();
      check(recv(bulk,buffer,sizeof buffer,MSG_DONTWAIT)>4,"a buffered 96 KiB frame is read and answered in one pass");
      close(bulk);server.poll();
    }
    {
      // Requests followed at once by the peer's shutdown still run and are
      // answered: draining reads them and the shutdown in one pass. Twelve,
      // so some are left past the eight handled per pass.
      int closing=connect_to(path);server.poll();
      // Each is refused before negotiation with a small reply, so all eight
      // replies of a pass leave in that pass and only the pending requests
      // keep the connection open.
      auto small=ff::frame({{"v",1},{"id","s"},{"method","state.get"},{"params",ff::Json::object()},{"deadlineMs",ff::wall_ms()+5000}});
      std::string burst;for(int i=0;i<12;++i)burst+=small;
      check(send(closing,burst.data(),burst.size(),0)==static_cast<ssize_t>(burst.size()),"send before shutdown");
      check(shutdown(closing,SHUT_WR)==0,"half-close");
      server.poll();
      auto reply=read_frames(closing,12,[&]{server.poll();});
      check(reply.size()==12,"every request sent before shutdown is answered, past the per-pass limit");
      server.poll();check(recv(closing,buffer,sizeof buffer,MSG_DONTWAIT)==0,"the host closes after answering");
      close(closing);
    }
    {
      // Back-pressure, not disconnect: while a frame waits for the frame
      // phase, the peer keeps sending past one maximum frame. The host stops
      // reading at a full input buffer, and every request is answered once
      // the frame loop resumes.
      int flood=connect_to(path);server.poll();
      constexpr int count=80;
      std::thread writer([&]{
        auto held=ff::frame({{"v",1},{"id","held"},{"method","media.seek"},{"params",ff::Json::object()}});
        if(send(flood,held.data(),held.size(),0)!=static_cast<ssize_t>(held.size()))std::cerr<<"flood: short send of held frame\n";
        auto filler=ff::frame({{"v",1},{"id","f"},{"method","state.get"},{"params",ff::Json::object()},{"pad",std::string(64*1024,'x')}});
        for(int i=0;i<count;++i)if(send(flood,filler.data(),filler.size(),0)!=static_cast<ssize_t>(filler.size()))std::cerr<<"flood: short send "<<i<<"\n";
      });
      for(int pass=0;pass<200;++pass){server.poll(ff::Server::Phase::swap);std::this_thread::sleep_for(std::chrono::milliseconds(1));}
      check(recv(flood,buffer,1,MSG_DONTWAIT|MSG_PEEK)<0&&errno==EAGAIN,"a peer past one frame of input is held, not closed");
      auto replies=read_frames(flood,count+1,[&]{server.poll();});
      writer.join();
      check(replies.size()==count+1,"every pipelined request is answered after back-pressure");
      close(flood);server.poll();
    }
    {
      // A reply larger than the socket buffer is written across passes and
      // arrives whole (the write loop's partial sends and EAGAIN).
      ff::Json items=ff::Json::array();
      for(int i=0;i<900;++i)items.push_back({{"id","w"+std::to_string(i)},{"source","https://example.org/"+std::string(900,'w')+std::to_string(i)}});
      playback.command("playback.replace",{{"playlist",{{"items",items}}}});
      int large_reply=connect_to(path);server.poll();
      auto hi=ff::frame({{"v",1},{"id","h"},{"method","hello"},{"params",{{"client","write-test"},{"versions",{1}}}}});
      check(send(large_reply,hi.data(),hi.size(),0)==static_cast<ssize_t>(hi.size()),"send hello for a large reply");
      auto replies=read_frames(large_reply,1,[&]{server.poll();});
      check(replies.size()==1&&replies[0]["result"]["snapshot"]["playlist"]["items"].size()==900,"a large reply arrives whole");
      close(large_reply);server.poll();
    }
    {
      // Admission off the host loop (feral-file#3597 step 3): a large frame is
      // parsed, and its playlist validated, on a worker thread. A low
      // threshold exercises that path with small documents.
      ff::Store admit_store((directory/"admit.sqlite").string());ff::Playback admitted(admit_store);ff::Protocol admit_protocol(admitted);
      const auto admit_path=(directory/"asock").string();
      ff::Server admit_server(admit_path,admit_protocol,[&]{return now;},2048);
      const auto pass=[&]{admit_server.poll();};
      // A frame larger than the socket buffer only fits while the server
      // reads, so the send is interleaved with server passes.
      const auto send_polled=[&](int fd,const ff::Json& request){
        // O_NONBLOCK, not MSG_DONTWAIT: macOS blocks a large send on a Unix
        // socket despite the flag.
        fcntl(fd,F_SETFL,fcntl(fd,F_GETFL)|O_NONBLOCK);
        const auto wire=ff::frame(request);size_t sent=0;
        for(int tries=0;sent<wire.size()&&tries<100000;++tries){
          const auto n=send(fd,wire.data()+sent,wire.size()-sent,MSG_DONTWAIT);
          if(n>0)sent+=static_cast<size_t>(n);else pass();
        }
        check(sent==wire.size(),"send a large request");
      };
      int peer=connect_to(admit_path);pass();
      send_polled(peer,{{"v",1},{"id","h"},{"method","hello"},{"params",{{"client","admit-test"},{"versions",{2,1}}}}});
      auto greeting=read_frames(peer,1,pass);check(greeting.size()==1,"hello before admission");
      const auto instance=greeting[0]["result"]["instance"];
      const auto large=[](const std::string& id,int count,const std::string& scheme="https://"){
        ff::Json items=ff::Json::array();
        for(int i=0;i<count;++i)items.push_back({{"id",id+std::to_string(i)},{"source",scheme+"example.org/"+std::string(200,'a')+std::to_string(i)}});
        return ff::Json{{"id",id},{"items",items}};
      };
      const auto mutate=[&](const std::string& id,const char* method,ff::Json params,const std::string& key,uint64_t generation){
        return ff::Json{{"v",1},{"id",id},{"method",method},{"params",std::move(params)},{"instance",instance},
                        {"generation",generation},{"deadlineMs",ff::wall_ms()+20000},{"key",key}};
      };
      // A large cast, then a small read pipelined behind it: both answered,
      // in order, and the read already sees the cast.
      const auto first=large("first",40);
      send_polled(peer,mutate("cast","playback.replace",{{"playlist",first}},"k1",admitted.generation()));
      send_polled(peer,{{"v",1},{"id","read"},{"method","state.get"},{"params",ff::Json::object()},{"deadlineMs",ff::wall_ms()+20000}});
      auto replies=read_frames(peer,2,pass);
      check(replies.size()==2&&replies[0]["id"]=="cast"&&replies[0].contains("result")&&replies[1]["id"]=="read","an admitted cast and a later read are answered in order");
      check(replies[1]["result"]["playlistRef"]["itemCount"]==40&&admitted.document(admitted.state()["playlist"])==first,"the admitted document is the one cast");
      check(admitted.playlist_for(replies[1]["result"]["playlistRef"]["digest"].get<std::string>())->validated,"the admitted document was validated off the loop");
      // The same request again (same key) returns the receipt and runs nothing.
      const auto generation=admitted.generation();
      auto retry=mutate("again","playback.replace",{{"playlist",first}},"k1",1);
      send_polled(peer,retry);
      replies=read_frames(peer,1,pass);
      check(replies.size()==1&&replies[0]["id"]=="again"&&replies[0].contains("result")&&admitted.generation()==generation,"a retried large cast returns its receipt");
      // A playlist the player refuses: the request's own id and code, and the
      // current playlist stays.
      send_polled(peer,mutate("bad","playback.replace",{{"playlist",large("bad",40,"gopher://")}},"k2",admitted.generation()));
      replies=read_frames(peer,1,pass);
      check(replies.size()==1&&replies[0]["id"]=="bad"&&replies[0]["error"]["code"]=="playlist_invalid"&&admitted.document(admitted.state()["playlist"])["id"]=="first","an invalid large playlist is refused with the request id");
      // The checks receive() makes first still win over the playlist.
      send_polled(peer,mutate("stale","playback.replace",{{"playlist",large("bad",40,"gopher://")}},"k3",admitted.generation()+7));
      replies=read_frames(peer,1,pass);
      check(replies.size()==1&&replies[0]["error"]["code"]=="stale_generation","a stale generation is reported before the playlist is judged");
      // A large frame that is not JSON is answered, and the connection lives.
      const std::string junk(4096,'x');const uint32_t size=htonl(static_cast<uint32_t>(junk.size()));
      check(send(peer,&size,4,0)==4&&send(peer,junk.data(),junk.size(),0)==static_cast<ssize_t>(junk.size()),"send a large frame that is not JSON");
      replies=read_frames(peer,1,pass);
      check(replies.size()==1&&replies[0]["id"].is_null()&&replies[0]["error"]["code"]=="invalid_json","a large frame that is not JSON is refused");
      // A boot playlist takes the same path.
      send_polled(peer,mutate("boot","boot.set",{{"playlist",large("boot",40)}},"k4",admitted.generation()));
      replies=read_frames(peer,1,pass);
      check(replies.size()==1&&replies[0].contains("result")&&admitted.document(admitted.state()["boot"]["playlist"])["id"]=="boot","a large boot playlist is admitted");
      // A large playback.update still waits for the frame phase.
      ff::Json refreshed=large("first",41)["items"];
      send_polled(peer,mutate("update","playback.update",{{"items",refreshed}},"k5",admitted.generation()));
      for(int i=0;i<200;++i){admit_server.poll(ff::Server::Phase::swap);std::this_thread::sleep_for(std::chrono::milliseconds(1));}
      check(recv(peer,buffer,1,MSG_DONTWAIT|MSG_PEEK)<0,"a large update admitted during a swap waits for the frame phase");
      replies=read_frames(peer,1,pass);
      check(replies.size()==1&&replies[0]["id"]=="update"&&replies[0].contains("result")&&admitted.document(admitted.state()["playlist"])["items"].size()==41,"the held update runs in the frame phase");
      // One request is one request on either side of the threshold: a retry
      // whose frame crosses it (a longer id) still gets its receipt.
      const auto tiny=large("tiny",4);
      auto small_first=mutate("s","playback.replace",{{"playlist",tiny}},"k7",admitted.generation());
      check(ff::frame(small_first).size()<2048,"the first frame is under the threshold");
      send_polled(peer,small_first);replies=read_frames(peer,1,pass);
      check(replies.size()==1&&replies[0].contains("result"),"a small cast is applied");
      const auto after_small=admitted.generation();
      auto long_retry=small_first;long_retry["id"]=std::string(64,'r');long_retry["deadlineMs"]=ff::wall_ms()+20000;
      // Padding that is not part of the request: JSON whitespace between members.
      auto padded=long_retry.dump();padded.insert(1,std::string(4096,' '));
      const uint32_t padded_size=htonl(static_cast<uint32_t>(padded.size()));
      fcntl(peer,F_SETFL,fcntl(peer,F_GETFL)&~O_NONBLOCK);
      std::thread padded_writer([&]{send(peer,&padded_size,4,0);send(peer,padded.data(),padded.size(),0);});
      replies=read_frames(peer,1,pass);padded_writer.join();
      check(replies.size()==1&&replies[0].contains("result")&&admitted.generation()==after_small,"a retry across the admission threshold returns the receipt");
      // A frame that spells out the reference of an admitted request, under
      // its key, is a different operation.
      const auto held_digest=admitted.playlist_for(ff::sha256_hex(tiny.dump()))?ff::sha256_hex(tiny.dump()):std::string();
      check(!held_digest.empty(),"the small cast's document is held");
      send_polled(peer,mutate("forged","playback.replace",{{"playlist",{{"ref",held_digest}}}},"k7",admitted.generation()));
      replies=read_frames(peer,1,pass);
      check(replies.size()==1&&replies[0]["error"]["code"]=="idempotency_conflict","a spelled-out reference cannot collect an admitted request's receipt");
      send_polled(peer,mutate("forged2","playback.replace",{{"playlist",{{"ref",held_digest}}}},"k8",admitted.generation()));
      replies=read_frames(peer,1,pass);
      check(replies.size()==1&&replies[0]["error"]["code"]=="playlist_invalid","a spelled-out reference is not a playlist");
      // The command's own checks answer before the playlist's verdict, at any size.
      auto unknown=mutate("unknown","playback.replace",{{"playlist",large("bad",40,"gopher://")},{"bogus",true}},"k9",admitted.generation());
      send_polled(peer,unknown);replies=read_frames(peer,1,pass);
      check(replies.size()==1&&replies[0]["error"]["code"]=="invalid_params","an unknown param is reported before an invalid large playlist");
      // A clear ignores its playlist, valid or not, at any size.
      send_polled(peer,mutate("clear","boot.set",{{"clear",true},{"playlist",large("bad",40,"gopher://")}},"k10",admitted.generation()));
      replies=read_frames(peer,1,pass);
      check(replies.size()==1&&replies[0].contains("result")&&admitted.state()["boot"].is_null(),"a clear with a large invalid playlist still clears");
      // admit_frame() leaves alone what is not a playlist to take out.
      {
        const auto probe=[](ff::Json request){return ff::admit_frame(request.dump());};
        check(!probe({{"method","playback.replace"},{"params",7}}).document,"non-object params are left to receive()");
        check(!probe({{"method","playback.replace"},{"params",{{"playlist","text"}}}}).document,"a playlist that is not an object is left alone");
        check(!probe({{"method","playback.replace"},{"params",{{"playlist",{{"ref","abc"}}}}}}).document,"a spelled-out reference is not admitted");
        check(!probe({{"method","playback.update"},{"params",{{"items",ff::Json::array()}}}}).document,"playback.update carries no document");
        const auto listing=[](ff::Json source){ff::Json item={{"source",std::move(source)}};return ff::Json{{"items",ff::Json::array({item})}};};
        const auto wrong=probe({{"method","playback.replace"},{"params",{{"playlist",listing(7)}}}});
        check(wrong.document&&!wrong.document->validated,"a wrongly typed playlist is handed over unvalidated");
        const auto good=probe({{"method","playback.replace"},{"params",{{"playlist",listing("https://example.org/a")}}}});
        check(good.document&&good.document->validated&&ff::Documents::is_reference(good.request["params"]["playlist"]),"a valid playlist is validated and replaced by its reference");
        check(ff::admit_frame("not json").reply.has_value(),"a frame that is not JSON carries its reply");
      }
      // A peer that leaves while its cast is being admitted: the cast still
      // runs, its reply is dropped, and the server serves on.
      int leaver=connect_to(admit_path);pass();
      send_polled(leaver,{{"v",1},{"id","h"},{"method","hello"},{"params",{{"client","leaver"},{"versions",{1}}}}});
      check(read_frames(leaver,1,pass).size()==1,"the leaver negotiates");
      send_polled(leaver,mutate("gone","playback.replace",{{"playlist",large("gone",40)}},"k6",admitted.generation()));
      close(leaver);
      for(int i=0;i<50;++i){pass();std::this_thread::sleep_for(std::chrono::milliseconds(1));}
      send_polled(peer,{{"v",1},{"id","alive"},{"method","state.get"},{"params",ff::Json::object()},{"deadlineMs",ff::wall_ms()+20000}});
      replies=read_frames(peer,1,pass);
      check(replies.size()==1&&replies[0]["id"]=="alive","the server serves on after a peer left mid-admission");
      close(peer);pass();
    }
    {
      // A version 1 subscriber while two ~13.6 MiB documents are held (one
      // presented, one current): inline, its event would exceed even the
      // player's own frame (PR #546 review), and its released peer reads 4 MiB.
      ff::Store big_store((directory/"v1.sqlite").string());ff::Playback big(big_store);big.tick(1000,1000);ff::Protocol big_protocol(big);
      const auto big_path=(directory/"v1sock").string();
      ff::Server big_server(big_path,big_protocol,[&]{return now;});
      const auto pass=[&]{big_server.poll();};
      const auto huge=[](const std::string& id){
        ff::Json items=ff::Json::array();
        for(int i=0;i<2000;++i)items.push_back({{"id",id+std::to_string(i)},{"source","https://example.org/"+id+std::to_string(i)+"/"+std::string(6800,'q')}});
        return ff::Json{{"id",id},{"items",items}};
      };
      int subscriber=connect_to(big_path);pass();
      send_request(subscriber,{{"v",1},{"id","h"},{"method","hello"},{"params",{{"client","v1"},{"versions",{1}}}}});
      check(read_frames(subscriber,1,pass).size()==1,"a version 1 subscriber negotiates");
      send_request(subscriber,{{"v",1},{"id","s"},{"method","state.subscribe"},{"params",ff::Json::object()},{"deadlineMs",ff::wall_ms()+20000}});
      check(read_frames(subscriber,1,pass).size()==1,"and subscribes");
      big.command("playback.replace",{{"playlist",huge("first")}});
      auto id=big.desired()->id;big.committed(id);big.presented(id);
      big.command("playback.replace",{{"playlist",huge("second")}});
      // The subscriber stays connected and receives the reference form: a
      // released version 1 peer reads frames of at most 4 MiB.
      bool referenced=false;
      for(int round=0;round<20&&!referenced;++round){
        for(const auto& event:read_frames(subscriber,1,pass)){
          const auto& snapshot=event.contains("snapshot")?event["snapshot"]:event["result"]["snapshot"];
          check(ff::frame(event).size()<4*1024*1024,"every frame a version 1 subscriber receives fits 4 MiB");
          referenced|=snapshot.contains("playlistRef")&&!snapshot.contains("playlist")&&snapshot["playlistRef"]["id"]=="second";
        }
      }
      check(referenced,"a version 1 subscriber receives large playlists as references");
      check(big.desired()&&big.document(big.state()["playlist"])["id"]=="second","the host carries on");
      close(subscriber);
    }
    check_slow_swap(server,playback,path);
    std::filesystem::remove_all(directory);std::cout<<"socket framing, deadlines and slow presentation checks passed\n";
  }catch(const std::exception& error){std::filesystem::remove_all(directory);std::cerr<<error.what()<<'\n';return 1;}
}
