#include "server/shard_service.h"

#include <grpcpp/grpcpp.h>

#include <atomic>
#include <filesystem>
#include <optional>
#include <thread>
#include <vector>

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
      : service_(*LoadSegment(segment_path), options) {
    grpc::ServerBuilder builder;
    int port = 0;
    builder.AddListeningPort("127.0.0.1:0", grpc::InsecureServerCredentials(), &port);
    builder.RegisterService(&service_);
    server_ = builder.BuildAndStart();
    stub_ = v1::ShardService::NewStub(
        grpc::CreateChannel("127.0.0.1:" + std::to_string(port), grpc::InsecureChannelCredentials()));
  }
  ~Shard() { server_->Shutdown(); }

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

v1::SearchRequest Request(const std::string& pattern) {
  v1::SearchRequest r;
  r.set_pattern(pattern);
  return r;
}

class ShardServiceTest : public ::testing::Test {
 protected:
  std::string Segment(const std::string& generation, const std::vector<Doc>& docs) {
    std::filesystem::create_directories(dir_.file(generation));
    const std::string path = dir_.file(generation + "/shard-000.seg");
    testing::Build(path, docs);
    return path;
  }

  TempDir dir_;
};

TEST_F(ShardServiceTest, Search) {
  Shard shard(Segment("gen1", {{"linux", "a.c", "int foo;\nfoo foo\n"}, {"linux", "b.c", "bar\n"}}), {});
  v1::SearchResponse response;
  const auto status = shard.Search(Request("foo"), &response);
  ASSERT_TRUE(status.ok()) << status.error_message();
  EXPECT_EQ(response.generation(), "gen1");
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
  ASSERT_EQ(response.files(0).lines(1).ranges_size(), 2);
  EXPECT_EQ(response.files(0).lines(1).ranges(1).begin(), 4u);
}

TEST_F(ShardServiceTest, DefaultAndMaximumLimits) {
  std::vector<Doc> docs;
  std::string text;
  for (int i = 0; i < 30; ++i) text += "foo\n";
  for (int i = 0; i < 1100; ++i) docs.push_back({"r", std::to_string(i), text});
  Shard shard(Segment("g", docs), {});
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
  Shard shard(Segment("g", {{"r", "a", "foo"}}), {});
  v1::SearchResponse response;
  const auto status = shard.Search(Request("a("), &response);
  EXPECT_EQ(status.error_code(), grpc::StatusCode::INVALID_ARGUMENT);
  EXPECT_NE(status.error_message().find("missing )"), std::string::npos) << status.error_message();
}

TEST_F(ShardServiceTest, FullQueueIsResourceExhausted) {
  Shard shard(Segment("g", {{"r", "a", "foo"}}),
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
  std::optional<Shard> shard(std::in_place, Segment("g", {{"r", "a", "foo"}}),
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

TEST_F(ShardServiceTest, TimeBudgetGivesAPartialAnswer) {
  std::vector<Doc> docs;
  for (int i = 0; i < 2000; ++i) docs.push_back({"r", std::to_string(i), "foo\n"});
  Shard shard(Segment("g", docs), {.inject_delay = 20ms, .inject_delay_fraction = 1});
  auto request = Request("foo");
  request.set_time_budget_ms(1);
  v1::SearchResponse response;
  ASSERT_TRUE(shard.Search(request, &response).ok());
  EXPECT_TRUE(response.incomplete()) << "waiting counts against the budget";
}

TEST_F(ShardServiceTest, SwapsSegmentsUnderLoad) {
  const std::string first = Segment("one", {{"r", "a", "foo\n"}});
  const std::string second = Segment("two", {{"r", "a", "foo\nfoo\n"}});
  Shard shard(first, {});
  std::atomic<bool> done = false;
  std::atomic<int> searches = 0;
  std::vector<std::thread> clients;
  for (int i = 0; i < 4; ++i) {
    clients.emplace_back([&] {
      while (!done) {
        v1::SearchResponse response;
        const auto status = shard.Search(Request("foo"), &response);
        ASSERT_TRUE(status.ok()) << status.error_message();
        ASSERT_EQ(response.stats().lines_matched(), response.generation() == "one" ? 1u : 2u);
        ++searches;
      }
    });
  }
  for (int i = 0; i < 200; ++i) {
    shard.service().Swap(*LoadSegment(i % 2 ? first : second));
    std::this_thread::sleep_for(1ms);
  }
  done = true;
  for (auto& c : clients) c.join();
  EXPECT_GT(searches, 100);
}

TEST_F(ShardServiceTest, GenerationIsTheResolvedDirectory) {
  Segment("gen7", {{"r", "a", "foo"}});
  std::filesystem::create_directory_symlink("gen7", dir_.file("current"));
  const auto loaded = LoadSegment(dir_.file("current/shard-000.seg"));
  ASSERT_TRUE(loaded.ok()) << loaded.status();
  EXPECT_EQ(loaded->generation, "gen7");
  EXPECT_EQ(LoadSegment(dir_.file("current/shard-001.seg")).status().code(), absl::StatusCode::kNotFound);
}

TEST_F(ShardServiceTest, Info) {
  Shard shard(Segment("g", {{"r", "a", "foobar"}, {"r", "b", ""}}), {});
  grpc::ClientContext context;
  v1::InfoResponse info;
  ASSERT_TRUE(shard.stub().Info(&context, {}, &info).ok());
  EXPECT_EQ(info.generation(), "g");
  EXPECT_EQ(info.files(), 2u);
  EXPECT_EQ(info.content_bytes(), 6u);
  EXPECT_EQ(info.trigrams(), 4u);
  EXPECT_GT(info.index_bytes(), 0u);
}

}  // namespace
}  // namespace trawl
