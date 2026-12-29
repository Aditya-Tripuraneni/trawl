#include "server/shard_service.h"

#include <grpcpp/grpcpp.h>

#include <atomic>
#include <optional>
#include <random>
#include <thread>
#include <vector>

#include "absl/base/config.h"
#include "test_util.h"

namespace trawl {
namespace {

using namespace std::chrono_literals;
using testing::Doc;
using testing::TempDir;

// A real server on a loopback port.
class Shard {
 public:
  Shard(const std::string& segment_path, const ShardOptions& options)
      : service_(*Segment::Open(segment_path), options) {
    grpc::ServerBuilder builder;
    int port = 0;
    builder.AddListeningPort("127.0.0.1:0", grpc::InsecureServerCredentials(), &port);
    builder.RegisterService(&service_);
    server_ = builder.BuildAndStart();
    stub_ = v1::ShardService::NewStub(
        grpc::CreateChannel("127.0.0.1:" + std::to_string(port), grpc::InsecureChannelCredentials()));
  }
  ~Shard() { server_->Shutdown(); }

  // As SIGTERM does: ends the calls that take longer than `drain`.
  void Stop(std::chrono::milliseconds drain) { server_->Shutdown(std::chrono::system_clock::now() + drain); }

  v1::ShardService::Stub& stub() { return *stub_; }
  ShardServiceImpl& service() { return service_; }

  grpc::Status Search(const v1::SearchRequest& request, v1::SearchResponse* response) {
    grpc::ClientContext context;
    return stub_->Search(&context, request, response);
  }

 private:
  ShardServiceImpl service_;
  std::unique_ptr<grpc::Server> server_;
  std::unique_ptr<v1::ShardService::Stub> stub_;
};

std::vector<std::string> Generations(Shard& shard) {
  grpc::ClientContext context;
  v1::InfoResponse info;
  EXPECT_TRUE(shard.stub().Info(&context, {}, &info).ok());
  EXPECT_EQ(info.generation(), info.generations(0));
  return {info.generations().begin(), info.generations().end()};
}

v1::SearchRequest Request(const std::string& pattern) {
  v1::SearchRequest r;
  r.set_pattern(pattern);
  return r;
}

class ShardServiceTest : public ::testing::Test {
 protected:
  std::string Build(const std::string& generation, const std::vector<Doc>& docs, uint32_t shard = 1,
                    uint32_t shard_count = 3) {
    const std::string path = dir_.file(generation + ".seg");
    testing::Build(path, docs, {.generation = generation, .shard = shard, .shard_count = shard_count});
    return path;
  }

  // A segment with one file, whose name tells which segment it is.
  std::shared_ptr<const Segment> Open(const std::string& generation, uint32_t shard = 1, uint32_t shard_count = 3) {
    return *Segment::Open(Build(generation, {{"r", "file of " + generation, "foo\n"}}, shard, shard_count));
  }

  TempDir dir_;
};

TEST_F(ShardServiceTest, Search) {
  Shard shard(Build("gen1", {{"linux", "a.c", "int foo;\nfoo foo\n"}, {"linux", "b.c", "bar\n"}}), {});
  v1::SearchResponse response;
  const auto status = shard.Search(Request("foo"), &response);
  ASSERT_TRUE(status.ok()) << status.error_message();
  EXPECT_EQ(response.generation(), "gen1");
  EXPECT_EQ(response.shard(), 1u);
  EXPECT_EQ(response.shard_count(), 3u);
  EXPECT_FALSE(response.incomplete());
  EXPECT_EQ(response.stats().files_matched(), 1u);
  EXPECT_EQ(response.stats().lines_matched(), 2u);
  EXPECT_EQ(response.stats().files_total(), 2u);
  EXPECT_EQ(response.stats().files_scanned(), 1u) << "the index rules out b.c";
  ASSERT_EQ(response.files_size(), 1);
  EXPECT_EQ(response.files(0).repo(), "linux");
  EXPECT_EQ(response.files(0).path(), "a.c");
  ASSERT_EQ(response.files(0).lines_size(), 2);
  EXPECT_EQ(response.files(0).lines(1).line_number(), 2u);
  EXPECT_EQ(response.files(0).lines(1).text(), "foo foo");
  ASSERT_EQ(response.files(0).lines(1).match_offsets_size(), 4) << "a begin and an end for each of two";
  EXPECT_EQ(response.files(0).lines(1).match_offsets(2), 4u);
}

TEST_F(ShardServiceTest, DefaultAndMaximumLimits) {
  std::vector<Doc> docs;
  std::string text;
  for (int i = 0; i < 30; ++i) text += "foo\n";
  for (int i = 0; i < 1100; ++i) docs.push_back({"r", std::to_string(i), text});
  Shard shard(Build("g", docs), {});
  v1::SearchResponse response;
  ASSERT_TRUE(shard.Search(Request("foo"), &response).ok());
  EXPECT_EQ(response.files_size(), 50);
  EXPECT_EQ(response.files(0).lines_size(), 10);
  auto request = Request("foo");
  request.set_max_files(1000000);
  request.set_max_lines_per_file(1);
  response.Clear();
  ASSERT_TRUE(shard.Search(request, &response).ok());
  EXPECT_EQ(response.files_size(), 1000);
  EXPECT_EQ(response.stats().files_matched(), 1100u);
}

TEST_F(ShardServiceTest, BadPatternIsInvalidArgument) {
  Shard shard(Build("g", {{"r", "a", "foo"}}), {});
  v1::SearchResponse response;
  const auto status = shard.Search(Request("a("), &response);
  EXPECT_EQ(status.error_code(), grpc::StatusCode::INVALID_ARGUMENT);
  EXPECT_NE(status.error_message().find("missing )"), std::string::npos) << status.error_message();
}

TEST_F(ShardServiceTest, FullQueueIsResourceExhausted) {
  Shard shard(Build("g", {{"r", "a", "foo"}}),
              {.workers = 1, .max_queued = 1, .inject_delay = 300ms, .inject_delay_fraction = 1});
  std::atomic<int> refused = 0;
  std::atomic<int> answered = 0;
  std::vector<std::thread> clients;
  for (int i = 0; i < 8; ++i) {
    clients.emplace_back([&] {
      v1::SearchResponse response;
      const auto status = shard.Search(Request("foo"), &response);
      refused += status.error_code() == grpc::StatusCode::RESOURCE_EXHAUSTED;
      answered += status.ok();
    });
  }
  for (auto& c : clients) c.join();
  EXPECT_GE(answered, 1);
  EXPECT_GE(refused, 1);
  EXPECT_EQ(answered + refused, 8);
}

TEST_F(ShardServiceTest, CancellationFreesTheWorker) {
  // One worker, and every search would hold it for ten seconds.
  std::optional<Shard> shard(
      std::in_place, Build("g", {{"r", "a", "foo"}}),
      ShardOptions{.workers = 1, .max_queued = 10, .inject_delay = 10s, .inject_delay_fraction = 1});
  const auto start = std::chrono::steady_clock::now();
  for (int i = 0; i < 3; ++i) {
    grpc::ClientContext context;
    context.set_deadline(std::chrono::system_clock::now() + 100ms);
    v1::SearchResponse response;
    const auto status = shard->stub().Search(&context, Request("foo"), &response);
    EXPECT_EQ(status.error_code(), grpc::StatusCode::DEADLINE_EXCEEDED);
  }
  shard.reset();  // waits for the worker
  EXPECT_LT(std::chrono::steady_clock::now() - start, 5s);
}

// Whether a line matches takes RE2 milliseconds here, but before it finds each
// "a" to highlight, it follows the other branch to the end of the line. For the
// ten lines that takes some twenty seconds.
std::vector<Doc> SlowToShow() {
  std::string text;
  for (int i = 0; i < 10; ++i) text += std::string(1000, 'a') + "\n";
  return {{"r", "p", text}};
}
constexpr char kSlowToShow[] = "(?:(?:(?:.)?){1000})*Z|a";

// Finding out whether the lines match cannot be interrupted, and takes ten
// seconds with the thread sanitizer.
#if defined(ABSL_HAVE_THREAD_SANITIZER) || defined(ABSL_HAVE_ADDRESS_SANITIZER)
constexpr auto kSoon = 60s;
#else
constexpr auto kSoon = 5s;
#endif

TEST_F(ShardServiceTest, CancellationFreesTheWorkerWhileItShowsMatches) {
  std::optional<Shard> shard(std::in_place, Build("g", SlowToShow()), ShardOptions{.workers = 1});
  grpc::ClientContext context;
  context.set_deadline(std::chrono::system_clock::now() + 1s);
  v1::SearchResponse response;
  const auto status = shard->stub().Search(&context, Request(kSlowToShow), &response);
  EXPECT_EQ(status.error_code(), grpc::StatusCode::DEADLINE_EXCEEDED);
  const auto start = std::chrono::steady_clock::now();
  shard.reset();  // waits for the worker
  EXPECT_LT(std::chrono::steady_clock::now() - start, kSoon);
}

TEST_F(ShardServiceTest, ShutsDownInTimeWhileItShowsMatches) {
  std::optional<Shard> shard(std::in_place, Build("g", SlowToShow()), ShardOptions{.workers = 1});
  std::thread client([&] {
    v1::SearchResponse response;
    EXPECT_FALSE(shard->Search(Request(kSlowToShow), &response).ok());
  });
  std::this_thread::sleep_for(1s);
  const auto start = std::chrono::steady_clock::now();
  shard->Stop(100ms);
  client.join();
  shard.reset();
  EXPECT_LT(std::chrono::steady_clock::now() - start, kSoon);
}

TEST_F(ShardServiceTest, TimeBudgetGivesAPartialAnswer) {
  std::vector<Doc> docs;
  for (int i = 0; i < 2000; ++i) docs.push_back({"r", std::to_string(i), "foo\n"});
  Shard shard(Build("g", docs), {.inject_delay = 20ms, .inject_delay_fraction = 1});
  auto request = Request("foo");
  request.set_time_budget_ms(1);
  v1::SearchResponse response;
  ASSERT_TRUE(shard.Search(request, &response).ok());
  EXPECT_TRUE(response.incomplete()) << "waiting counts against the budget";
}

// RE2 needs about ten seconds to find that kSlowPattern matches nothing in here.
std::vector<Doc> SlowDocs() {
  std::mt19937 rng(1);
  std::string text;
  while (text.size() < 64 << 10) {
    for (int i = 0; i < 88; ++i) text += "abcdefghijklmnopq "[rng() % 18];
    text += "!\n";
  }
  std::vector<Doc> docs(200, {"r", "", text});
  for (size_t i = 0; i < docs.size(); ++i) docs[i].path = std::to_string(i);
  docs.push_back({"r", "needle", "a needle\n"});
  return docs;
}
constexpr char kSlowPattern[] = "[a-h][^!]{100}!";

TEST_F(ShardServiceTest, SmallSearchDoesNotWaitForLargeOnes) {
  Shard shard(Build("g", SlowDocs()), {.workers = 1});
  std::vector<grpc::ClientContext> contexts(4);
  std::atomic<size_t> unfinished = contexts.size();
  std::vector<std::thread> clients;
  for (grpc::ClientContext& context : contexts) {
    clients.emplace_back([&] {
      v1::SearchResponse response;
      const auto status = shard.stub().Search(&context, Request(kSlowPattern), &response);
      --unfinished;
      EXPECT_EQ(status.error_code(), grpc::StatusCode::CANCELLED) << status.error_message();
    });
  }
  std::this_thread::sleep_for(50ms);  // for the large ones to arrive
  grpc::ClientContext context;
  context.set_deadline(std::chrono::system_clock::now() + 5s);
  v1::SearchResponse response;
  const auto status = shard.stub().Search(&context, Request("needle"), &response);
  EXPECT_TRUE(status.ok()) << status.error_message();
  EXPECT_EQ(unfinished, contexts.size()) << "the small search waited for a large one";
  EXPECT_EQ(response.stats().files_matched(), 1u);
  for (grpc::ClientContext& large : contexts) large.TryCancel();
  for (auto& c : clients) c.join();
}

TEST_F(ShardServiceTest, AnswerDoesNotDependOnTheNumberOfThreads) {
  std::vector<Doc> docs(12800, {"r", "", ""});
  for (size_t i = 0; i < docs.size(); ++i) {
    docs[i].path = std::to_string(i);
    for (size_t line = 0; line < 20; ++line)
      docs[i].content += "nothing to see here, only text that takes a while to read\n";
  }
  const std::string segment = Build("g", docs);
  std::string expected;
  for (const size_t workers : {1, 2, 8}) {
    Shard shard(segment, {.workers = workers});
    v1::SearchResponse response;
    ASSERT_TRUE(shard.Search(Request("to (read|see)"), &response).ok());
    EXPECT_EQ(response.stats().files_matched(), 12800u);
    response.mutable_stats()->clear_engine_micros();
    if (expected.empty()) expected = response.SerializeAsString();
    EXPECT_EQ(response.SerializeAsString(), expected) << workers << " workers";
  }
}

TEST_F(ShardServiceTest, SwapsSegmentsUnderLoad) {
  const std::string first = Build("one", {{"r", "a", "foo\n"}});
  const std::string second = Build("two", {{"r", "a", "foo\nfoo\n"}});
  Shard shard(first, {});
  std::atomic<bool> done = false;
  std::atomic<int> searches = 0;
  std::vector<std::thread> clients;
  for (int i = 0; i < 4; ++i) {
    clients.emplace_back([&] {
      while (!done) {
        v1::SearchResponse response;
        const auto status = shard.Search(Request("foo"), &response);
        EXPECT_TRUE(status.ok()) << status.error_message();
        EXPECT_EQ(response.stats().lines_matched(), response.generation() == "one" ? 1u : 2u);
        ++searches;
      }
    });
  }
  for (int i = 0; i < 200 || searches < 200; ++i) {
    EXPECT_TRUE(shard.service().Swap(*Segment::Open(i % 2 ? first : second)).ok());
    std::this_thread::sleep_for(1ms);
  }
  done = true;
  for (auto& c : clients) c.join();
}

// While the shards change over to a new index one after another, the query server
// asks all of them for the same generation.
TEST_F(ShardServiceTest, SearchesTheGenerationThatIsAskedFor) {
  Shard shard(Build("old", {{"r", "file of old", "foo\n"}}), {});
  ASSERT_TRUE(shard.service().Swap(Open("new")).ok());
  const auto search = [&](const std::optional<std::string>& generation, const std::string& expected) {
    auto request = Request("foo");
    if (generation) request.set_generation(*generation);
    v1::SearchResponse response;
    const auto status = shard.Search(request, &response);
    ASSERT_TRUE(status.ok()) << status.error_message();
    EXPECT_EQ(response.generation(), expected);
    EXPECT_EQ(response.files(0).path(), "file of " + expected);
  };
  search(std::nullopt, "new");
  search("new", "new");
  search("old", "old");
  for (const char* unknown : {"older", ""}) {
    auto request = Request("foo");
    request.set_generation(unknown);
    v1::SearchResponse response;
    const auto status = shard.Search(request, &response);
    EXPECT_EQ(status.error_code(), grpc::StatusCode::NOT_FOUND) << unknown;
    EXPECT_NE(status.error_message().find('"' + std::string(unknown) + '"'), std::string::npos)
        << status.error_message();
  }
}

TEST_F(ShardServiceTest, AnEmptyNameIsAGenerationLikeAnyOther) {
  Shard shard(Build("", {{"r", "p", "foo\n"}}), {});
  ASSERT_TRUE(shard.service().Swap(Open("new")).ok());
  EXPECT_EQ(Generations(shard), (std::vector<std::string>{"new", ""}));
  auto request = Request("foo");
  request.set_generation("");
  v1::SearchResponse response;
  ASSERT_TRUE(shard.Search(request, &response).ok());
  EXPECT_EQ(response.files(0).path(), "p");
}

TEST_F(ShardServiceTest, KeepsOneGenerationBesidesTheCurrentOne) {
  Shard shard(Build("a", {}), {});
  EXPECT_EQ(Generations(shard), (std::vector<std::string>{"a"}));
  auto b = Open("b");
  const std::weak_ptr<const Segment> watch = b;
  ASSERT_TRUE(shard.service().Swap(std::move(b)).ok());
  EXPECT_EQ(Generations(shard), (std::vector<std::string>{"b", "a"}));
  ASSERT_TRUE(shard.service().Swap(Open("c")).ok());
  EXPECT_EQ(Generations(shard), (std::vector<std::string>{"c", "b"}));
  EXPECT_FALSE(watch.expired());
  ASSERT_TRUE(shard.service().Swap(Open("d")).ok());
  EXPECT_EQ(Generations(shard), (std::vector<std::string>{"d", "c"}));
  EXPECT_TRUE(watch.expired()) << "the file stays mapped, and its space taken";
}

TEST_F(ShardServiceTest, LoadingTheSameGenerationAgainKeepsThePreviousOne) {
  Shard shard(Build("a", {}), {});
  ASSERT_TRUE(shard.service().Swap(Open("b")).ok());
  ASSERT_TRUE(shard.service().Swap(Open("b")).ok());
  EXPECT_EQ(Generations(shard), (std::vector<std::string>{"b", "a"}));
}

TEST_F(ShardServiceTest, GoesBackToThePreviousGeneration) {
  Shard shard(Build("a", {}), {});
  ASSERT_TRUE(shard.service().Swap(Open("b")).ok());
  ASSERT_TRUE(shard.service().Swap(Open("a")).ok());
  EXPECT_EQ(Generations(shard), (std::vector<std::string>{"a", "b"}));
}

TEST_F(ShardServiceTest, StartsWithThePreviousGeneration) {
  Shard shard(Build("b", {}), {});
  ASSERT_TRUE(shard.service().AddPrevious(Open("a")).ok());
  EXPECT_EQ(Generations(shard), (std::vector<std::string>{"b", "a"}));
}

// As after an ingester that was stopped between naming the previous generation
// and naming the current one.
TEST_F(ShardServiceTest, DoesNotOfferTheCurrentGenerationTwice) {
  Shard shard(Build("a", {}), {});
  ASSERT_TRUE(shard.service().AddPrevious(Open("a")).ok());
  EXPECT_EQ(Generations(shard), (std::vector<std::string>{"a"}));
}

// The query server refuses answers from another shard, so with such a segment
// this server would be of no use at all. The old index still is.
TEST_F(ShardServiceTest, RefusesAnotherPartOfTheIndex) {
  Shard shard(Build("a", {}), {});
  EXPECT_FALSE(shard.service().Swap(Open("b", 2, 3)).ok()) << "another shard";
  EXPECT_FALSE(shard.service().Swap(Open("b", 1, 4)).ok()) << "of another number of shards";
  EXPECT_FALSE(shard.service().AddPrevious(Open("b", 2, 3)).ok()) << "another shard";
  EXPECT_FALSE(shard.service().AddPrevious(Open("b", 1, 4)).ok()) << "of another number of shards";
  EXPECT_EQ(Generations(shard), (std::vector<std::string>{"a"}));
}

TEST_F(ShardServiceTest, Info) {
  Shard shard(Build("g", {{"r", "a", "foobar"}, {"r", "b", ""}}), {});
  grpc::ClientContext context;
  v1::InfoResponse info;
  ASSERT_TRUE(shard.stub().Info(&context, {}, &info).ok());
  EXPECT_EQ(info.generation(), "g");
  EXPECT_EQ(info.shard(), 1u);
  EXPECT_EQ(info.shard_count(), 3u);
  EXPECT_EQ(info.generations_size(), 1);
  EXPECT_EQ(info.files(), 2u);
  EXPECT_EQ(info.content_bytes(), 6u);
  EXPECT_EQ(info.trigrams(), 4u);
  EXPECT_GT(info.index_bytes(), 0u);
}

}  // namespace
}  // namespace trawl
