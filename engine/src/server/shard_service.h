#pragma once

#include <chrono>
#include <memory>
#include <mutex>
#include <string>

#include "absl/status/status.h"
#include "absl/status/statusor.h"
#include "core/segment.h"
#include "server/worker_pool.h"
#include "trawl/v1/trawl.grpc.pb.h"

namespace trawl {

// A segment and the name of the index build it belongs to.
struct LoadedSegment {
  std::shared_ptr<const Segment> segment;
  std::string generation;
};

// Opens `path` for serving. An index build is a directory named after its
// generation, usually reached through a "current" symlink. The link is resolved
// once, so the name and the data always belong together.
absl::StatusOr<LoadedSegment> LoadSegment(const std::string& path);

struct ShardOptions {
  size_t workers = 4;
  size_t max_queued = 256;
  // Makes this replica slow on purpose, to show how the rest of the system
  // copes: this share of searches waits this long before starting.
  std::chrono::milliseconds inject_delay{0};
  double inject_delay_fraction = 0;
};

class ShardServiceImpl final : public v1::ShardService::CallbackService {
 public:
  ShardServiceImpl(LoadedSegment segment, const ShardOptions& options);

  // Serves a different segment from now on. Searches already running keep the
  // one they started with, which stays mapped until the last of them is done.
  void Swap(LoadedSegment segment);

  grpc::ServerUnaryReactor* Search(grpc::CallbackServerContext* context, const v1::SearchRequest* request,
                                   v1::SearchResponse* response) override;
  grpc::ServerUnaryReactor* Info(grpc::CallbackServerContext* context, const v1::InfoRequest* request,
                                 v1::InfoResponse* response) override;

 private:
  LoadedSegment Current() const;
  grpc::Status RunSearch(grpc::CallbackServerContext* context, const v1::SearchRequest& request,
                         std::chrono::steady_clock::time_point received, v1::SearchResponse* response) const;
  void MaybeDelay(const grpc::CallbackServerContext& context) const;

  const ShardOptions options_;
  mutable std::mutex mutex_;
  LoadedSegment current_;
  WorkerPool pool_;  // last, so that its threads stop before the rest goes away
};

}  // namespace trawl
