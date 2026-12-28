#pragma once

#include <condition_variable>
#include <cstddef>
#include <deque>
#include <mutex>
#include <thread>
#include <vector>

#include "absl/functional/any_invocable.h"

namespace trawl {

// A fixed number of threads fed by a queue of limited length. When the queue
// is full, new work is turned away at once: under overload, a quick refusal
// that the caller can retry elsewhere beats a slow answer.
class WorkerPool {
 public:
  using Task = absl::AnyInvocable<void() &&>;

  WorkerPool(size_t workers, size_t max_queued);
  ~WorkerPool();  // finishes everything already accepted
  WorkerPool(const WorkerPool&) = delete;
  WorkerPool& operator=(const WorkerPool&) = delete;

  // Returns false, without running the task, if the queue is full.
  [[nodiscard]] bool TrySubmit(Task task);

  // Like TrySubmit, but only if a thread is free to start right away.
  [[nodiscard]] bool TrySubmitIfIdle(Task task);

 private:
  void Run();

  const size_t max_queued_;
  std::mutex mutex_;
  std::condition_variable wake_;
  std::deque<Task> queue_;
  size_t idle_ = 0;  // threads waiting for work
  bool stopping_ = false;
  std::vector<std::thread> threads_;
};

}  // namespace trawl
