// Serves one index segment over gRPC.
//
// SIGHUP loads the segment again, for a new index build, and keeps the one until
// then for searches that ask for it. SIGTERM and SIGINT report "not serving", let
// running searches finish, and exit.

#include <getopt.h>
#include <grpcpp/ext/proto_server_reflection_plugin.h>
#include <grpcpp/grpcpp.h>
#include <grpcpp/health_check_service_interface.h>
#include <pthread.h>
#include <signal.h>
#include <unistd.h>

#include <cerrno>
#include <chrono>
#include <cstdio>
#include <cstdlib>
#include <memory>
#include <string>
#include <thread>
#include <type_traits>

#include "absl/log/globals.h"
#include "absl/log/initialize.h"
#include "absl/log/log.h"
#include "absl/status/status.h"
#include "absl/strings/numbers.h"
#include "absl/strings/str_cat.h"
#include "server/available_cpus.h"
#include "server/shard_service.h"

namespace {

constexpr auto kDrainTime = std::chrono::seconds(10);

constexpr char kUsage[] =
    "Usage: trawl-shard --segment FILE [options]\n"
    "\n"
    "  --segment FILE                 the segment to serve; may be reached through a symlink\n"
    "  --previous FILE                the same shard of the index build before, for searches that ask for it;\n"
    "                                 may be missing\n"
    "  --listen ADDRESS               where to listen (default 127.0.0.1:9000)\n"
    "  --workers N                    threads that search (default: one for each CPU this process may use);\n"
    "                                 one more is kept for small searches, and seldom busy\n"
    "  --queue N                      searches that may wait before new ones are refused (default 256)\n"
    "  --inject-delay-ms N            for experiments: how long to hold up a search\n"
    "  --inject-delay-fraction F      for experiments: the share of searches to hold up, 0 to 1\n"
    "  --stop-with-stdin              stop, as after TERM, when standard input ends: if that is a pipe, no later\n"
    "                                 than the process at its other end\n"
    "  --help                         show this message\n"
    "\n"
    "Signals: HUP loads the segment again, and keeps the one until then as the previous one;\n"
    "TERM and INT finish running searches and exit.\n"
    "\n"
    "Connections are not encrypted or authenticated. Keep the port on a private network.\n";

struct Flags {
  std::string segment;
  std::string previous;
  std::string listen = "127.0.0.1:9000";
  bool stop_with_stdin = false;
  trawl::ShardOptions shard{.workers = trawl::AvailableCpus()};
};

// Returns false if a value is not acceptable.
bool ParseFlags(int argc, char** argv, Flags* flags) {
  static constexpr option kOptions[] = {
      {"segment", required_argument, nullptr, 's'},
      {"previous", required_argument, nullptr, 'p'},
      {"listen", required_argument, nullptr, 'l'},
      {"workers", required_argument, nullptr, 'w'},
      {"queue", required_argument, nullptr, 'q'},
      {"inject-delay-ms", required_argument, nullptr, 'd'},
      {"inject-delay-fraction", required_argument, nullptr, 'f'},
      {"stop-with-stdin", no_argument, nullptr, 'e'},
      {"help", no_argument, nullptr, 'h'},
      {nullptr, 0, nullptr, 0},
  };
  const auto number = [](const char* text, uint32_t min, uint32_t max, auto* out) {
    uint32_t value = 0;
    if (!absl::SimpleAtoi(text, &value) || value < min || value > max) return false;
    *out = std::remove_reference_t<decltype(*out)>(value);
    return true;
  };
  bool ok = true;
  for (int c; (c = getopt_long(argc, argv, "h", kOptions, nullptr)) != -1;) {
    switch (c) {
      case 's':
        flags->segment = optarg;
        break;
      case 'p':
        flags->previous = optarg;
        break;
      case 'l':
        flags->listen = optarg;
        break;
      case 'w':
        ok &= number(optarg, 1, 1024, &flags->shard.workers);
        break;
      case 'q':
        ok &= number(optarg, 1, 1000000, &flags->shard.max_queued);
        break;
      case 'd':
        ok &= number(optarg, 0, 60000, &flags->shard.inject_delay);
        break;
      case 'f':
        ok &= absl::SimpleAtod(optarg, &flags->shard.inject_delay_fraction) &&
              flags->shard.inject_delay_fraction >= 0 && flags->shard.inject_delay_fraction <= 1;
        break;
      case 'e':
        flags->stop_with_stdin = true;
        break;
      case 'h':
        std::fputs(kUsage, stdout);
        std::exit(EXIT_SUCCESS);
      default:
        return false;
    }
  }
  return ok && optind == argc && !flags->segment.empty();
}

void SetServing(grpc::Server& server, bool serving) {
  auto* health = server.GetHealthCheckService();
  health->SetServingStatus(serving);
  health->SetServingStatus(std::string(trawl::v1::ShardService::service_full_name()), serving);
}

std::string Describe(const trawl::Segment& segment) {
  const trawl::SegmentIdentity& id = segment.identity();
  return absl::StrCat(segment.doc_count(), " files of generation ", id.generation, ", shard ", id.shard, " of ",
                      id.shard_count, " (from 0)");
}

// Without the previous segment, answers are as right as with it. They only cannot
// come from that generation while other shards still have it as their current one.
void LoadPrevious(const std::string& file, trawl::ShardServiceImpl& service) {
  auto segment = trawl::Segment::Open(file);
  if (absl::IsNotFound(segment.status())) return;  // this is the first index
  const std::string contents = segment.ok() ? Describe(**segment) : "";
  const absl::Status status = segment.ok() ? service.AddPrevious(*std::move(segment)) : segment.status();
  if (status.ok()) {
    LOG(INFO) << "can also search " << contents;
  } else {
    LOG(WARNING) << "going on without the previous segment: " << status.message();
  }
}

// Leaves a thread behind, which the end of the process ends.
void StopWithStdin() {
  std::thread([] {
    char ignored[256];
    ssize_t n;
    do {
      n = read(STDIN_FILENO, ignored, sizeof ignored);
    } while (n > 0 || (n < 0 && errno == EINTR));
    kill(getpid(), SIGTERM);
  }).detach();
}

int Serve(const Flags& flags, const sigset_t& signals) {
  auto segment = trawl::Segment::Open(flags.segment);
  if (!segment.ok()) {
    LOG(ERROR) << segment.status().message();
    return EXIT_FAILURE;
  }
  const std::string contents = Describe(**segment);
  trawl::ShardServiceImpl service(*std::move(segment), flags.shard);
  if (!flags.previous.empty()) LoadPrevious(flags.previous, service);

  grpc::EnableDefaultHealthCheckService(true);
  grpc::reflection::InitProtoReflectionServerBuilderPlugin();
  grpc::ServerBuilder builder;
  int port = 0;
  builder.AddListeningPort(flags.listen, grpc::InsecureServerCredentials(), &port);
  builder.RegisterService(&service);
  // Failing beats silently sharing a port with another process.
  builder.AddChannelArgument(GRPC_ARG_ALLOW_REUSEPORT, 0);
  // The query server pings while it waits, to notice dead connections. By
  // default gRPC would treat that many pings as abuse and hang up.
  builder.AddChannelArgument(GRPC_ARG_HTTP2_MIN_RECV_PING_INTERVAL_WITHOUT_DATA_MS, 5000);
  builder.AddChannelArgument(GRPC_ARG_KEEPALIVE_PERMIT_WITHOUT_CALLS, 1);
  const std::unique_ptr<grpc::Server> server = builder.BuildAndStart();
  if (server == nullptr || port == 0) {
    LOG(ERROR) << "cannot listen on " << flags.listen;
    return EXIT_FAILURE;
  }
  SetServing(*server, true);
  LOG(INFO) << "serving " << contents << " on " << flags.listen << " (port " << port << ") with " << flags.shard.workers
            << " workers";

  while (true) {
    int signal = 0;
    sigwait(&signals, &signal);
    if (signal != SIGHUP) break;
    auto next = trawl::Segment::Open(flags.segment);
    const std::string next_contents = next.ok() ? Describe(**next) : "";
    const absl::Status status = next.ok() ? service.Swap(*std::move(next)) : next.status();
    if (status.ok()) {
      LOG(INFO) << "switched to " << next_contents;
    } else {
      LOG(ERROR) << "keeping the old segment: " << status.message();
    }
  }

  LOG(INFO) << "shutting down";
  SetServing(*server, false);
  server->Shutdown(std::chrono::system_clock::now() + kDrainTime);
  server->Wait();
  return EXIT_SUCCESS;
}

}  // namespace

int main(int argc, char** argv) {
  Flags flags;
  if (!ParseFlags(argc, argv, &flags)) {
    std::fputs(kUsage, stderr);
    return 2;
  }
  // Blocked before any thread starts, so that only sigwait() sees them.
  sigset_t signals;
  sigemptyset(&signals);
  for (int s : {SIGHUP, SIGINT, SIGTERM}) sigaddset(&signals, s);
  pthread_sigmask(SIG_BLOCK, &signals, nullptr);

  absl::InitializeLog();
  absl::SetStderrThreshold(absl::LogSeverityAtLeast::kInfo);
  if (flags.stop_with_stdin) StopWithStdin();
  return Serve(flags, signals);
}
