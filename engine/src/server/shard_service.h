#pragma once

#include <chrono>
#include <memory>
#include <mutex>

#include "absl/status/status.h"
#include "core/segment.h"
#include "server/worker_pool.h"
#include "trawl/v1/trawl.grpc.pb.h"

namespace trawl {

struct ShardOptions {
  size_t workers = 4;       // threads shared by all searches; one more is kept for small ones
  size_t max_queued = 256;  // searches, beyond one per worker
  // Makes this replica slow on purpose, to show how the rest of the system
  // copes: this share of searches waits this long before starting.
  std::chrono::milliseconds inject_delay{0};
  double inject_delay_fraction = 0;
};

class ShardServiceImpl final : public v1::ShardService::CallbackService {
 public:
  ShardServiceImpl(std::shared_ptr<const Segment> segment, const ShardOptions& options);

  // Serves a new segment from now on. The one until now can still be searched by
  // naming its generation, so that the query server can go on using one
  // generation while the shards change over. The one before that goes away, once
  // the searches that began on it are done. Refuses another part of the index.
  absl::Status Swap(std::shared_ptr<const Segment> next);

  // Has a segment searched by naming its generation, as if Swap() had replaced
  // it. Refuses another part of the index.
  absl::Status AddPrevious(std::shared_ptr<const Segment> previous);

  grpc::ServerUnaryReactor* Search(grpc::CallbackServerContext* context, const v1::SearchRequest* request,
                                   v1::SearchResponse* response) override;
  grpc::ServerUnaryReactor* Info(grpc::CallbackServerContext* context, const v1::InfoRequest* request,
                                 v1::InfoResponse* response) override;

 private:
  absl::Status CheckSamePart(const Segment& other) const;
  // Returns null if there is no such generation.
  std::shared_ptr<const Segment> Find(const v1::SearchRequest& request) const;
  std::chrono::milliseconds PickDelay() const;

  const ShardOptions options_;
  mutable std::mutex mutex_;  // guards the segments
  std::shared_ptr<const Segment> current_;
  std::shared_ptr<const Segment> previous_;  // of another generation, or null
  WorkerPool pool_;                          // last, so that its threads stop before the rest goes away
};

}  // namespace trawl
