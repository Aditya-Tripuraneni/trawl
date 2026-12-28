#pragma once

#include <chrono>
#include <condition_variable>
#include <cstddef>
#include <memory>
#include <mutex>
#include <thread>
#include <vector>

namespace trawl {

// Work that is done in steps, so that a thread can turn to something more
// urgent between two of them.
class Job {
 public:
  virtual ~Job() = default;

  // Called first. Returns how many steps there are.
  virtual size_t Start() = 0;

  // Called once for each step, with several running at the same time if threads
  // are free. Returns false if the steps that have not begun can be left out.
  virtual bool Step(size_t i) = 0;

  // Called last, when no step is running any more.
  virtual void Finish() = 0;

  // Whether the steps still to come would return at once, for example because
  // nobody is waiting for the result any more. Asked on any thread.
  virtual bool Stopped() const = 0;
};

// A fixed number of threads that take turns between jobs. A turn is one step, or
// several if they are short.
//
// Jobs with the fewest steps left go first, so that a small one is not held up
// by large ones, however many there are. Every few turns the oldest job gets
// one instead, so that a stream of small jobs cannot hold up a large one
// forever.
//
// When too many jobs are waiting, new ones are turned away at once: under
// overload, a quick refusal that the caller can retry elsewhere beats a slow
// answer.
class WorkerPool {
 public:
  // A job with this many steps left, or one that has not started, is small.
  static constexpr size_t kSmallJob = 8;

  // How long a thread stays with a job before it looks for a more urgent one.
  // Looking means going through all jobs under a lock. After every short step,
  // that would make many threads wait for each other more than they work.
  static constexpr std::chrono::milliseconds kTurn{1};

  struct Threads {
    size_t for_any_job;
    // These leave large jobs alone, and so are free when a small one arrives.
    // Otherwise it would have to wait for a step to end, which takes far longer
    // than usual when other processes compete for the CPU.
    size_t for_small_jobs;
  };

  // Holds up to `max_queued` jobs more than there are threads for any job.
  WorkerPool(Threads threads, size_t max_queued);
  ~WorkerPool();  // finishes everything already accepted
  WorkerPool(const WorkerPool&) = delete;
  WorkerPool& operator=(const WorkerPool&) = delete;

  // Returns false, and drops the job, if there are too many already.
  [[nodiscard]] bool TrySubmit(std::unique_ptr<Job> job);

 private:
  struct Entry {
    std::unique_ptr<Job> job;
    bool started = false;
    size_t next = 0;   // the first step that has not begun
    size_t steps = 0;  // known once Start() has returned
    size_t running = 0;

    bool HasTurn() const { return !started || next < steps; }
    size_t StepsLeft() const { return steps - next; }
  };

  struct Worker {
    explicit Worker(bool only_small) : small_jobs_only(only_small) {}
    const bool small_jobs_only;
    bool asleep = false;
    std::condition_variable wake;
    std::thread thread;
  };

  void Run(Worker& worker);
  bool Takes(const Worker& worker, const Entry& entry) const {
    // The threads for large jobs may be gone already when the pool stops.
    return !worker.small_jobs_only || stopping_ || entry.StepsLeft() <= kSmallJob;
  }
  Entry* NextTurn(const Worker& worker);
  void TakeTurn(Entry& entry, const Worker& worker, std::unique_lock<std::mutex>& lock);
  void Wake(size_t count, const Entry& entry);
  std::unique_ptr<Job> Remove(const Entry& entry);

  const size_t max_jobs_;
  std::mutex mutex_;                          // guards everything below
  std::vector<std::unique_ptr<Entry>> jobs_;  // oldest first
  size_t turns_ = 0;
  bool stopping_ = false;
  std::vector<std::unique_ptr<Worker>> workers_;  // those for any job first
};

}  // namespace trawl
