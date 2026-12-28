#include "server/worker_pool.h"

#include <algorithm>
#include <utility>

namespace trawl {
namespace {

// One turn in this many goes to the oldest job. A lower number makes small jobs
// wait longer; a higher one does it to large jobs that keep being overtaken.
constexpr size_t kTurnsPerOldest = 4;

}  // namespace

WorkerPool::WorkerPool(Threads threads, size_t max_queued) : max_jobs_(threads.for_any_job + max_queued) {
  const std::lock_guard lock(mutex_);  // keeps the first threads waiting for the rest
  for (size_t i = 0; i < threads.for_any_job + threads.for_small_jobs; ++i) {
    Worker& worker = *workers_.emplace_back(std::make_unique<Worker>(i >= threads.for_any_job));
    worker.thread = std::thread([this, &worker] { Run(worker); });
  }
}

WorkerPool::~WorkerPool() {
  {
    const std::lock_guard lock(mutex_);
    stopping_ = true;
    for (const auto& worker : workers_) {
      worker->asleep = false;
      worker->wake.notify_one();
    }
  }
  for (const auto& worker : workers_) worker->thread.join();
}

bool WorkerPool::TrySubmit(std::unique_ptr<Job> job) {
  const std::lock_guard lock(mutex_);
  if (stopping_ || jobs_.size() >= max_jobs_) return false;
  jobs_.push_back(std::make_unique<Entry>(Entry{.job = std::move(job)}));
  Wake(1, *jobs_.back());
  return true;
}

void WorkerPool::Run(Worker& worker) {
  std::unique_lock lock(mutex_);
  while (true) {
    if (Entry* entry = NextTurn(worker)) {
      TakeTurn(*entry, worker, lock);
    } else if (stopping_) {
      return;  // the threads still at work finish what is left
    } else {
      worker.asleep = true;
      worker.wake.wait(lock, [&] { return !worker.asleep; });
    }
  }
}

// Picks the job that gets the next turn, or returns nullptr if there is none.
WorkerPool::Entry* WorkerPool::NextTurn(const Worker& worker) {
  const bool oldest_first = !worker.small_jobs_only && ++turns_ % kTurnsPerOldest == 0;
  Entry* best = nullptr;
  for (const auto& entry : jobs_) {
    if (!entry->HasTurn() || !Takes(worker, *entry)) continue;
    // Even before the oldest: ending a job takes no time, and makes room.
    if (oldest_first && entry->job->Stopped()) return entry.get();
    if (best == nullptr || (!oldest_first && entry->StepsLeft() < best->StepsLeft())) best = entry.get();
  }
  return best;
}

// Gives a job one turn, and does what comes before its first step and after its
// last. Called with the lock held, which is given up in the meantime.
void WorkerPool::TakeTurn(Entry& entry, const Worker& worker, std::unique_lock<std::mutex>& lock) {
  ++entry.running;
  if (!entry.started) {
    entry.started = true;
    lock.unlock();
    const size_t steps = entry.job->Start();
    lock.lock();
    entry.steps = steps;
    // This thread looks for its next turn right away, so it needs no waking.
    if (steps > 0) Wake(Takes(worker, entry) ? steps - 1 : steps, entry);
  } else {
    const auto end = std::chrono::steady_clock::now() + kTurn;
    do {
      const size_t step = entry.next++;
      lock.unlock();
      const bool go_on = entry.job->Step(step);
      lock.lock();
      if (!go_on) entry.steps = entry.next;
    } while (entry.next < entry.steps && std::chrono::steady_clock::now() < end);
  }
  --entry.running;
  if (entry.running > 0 || entry.HasTurn()) return;

  std::unique_ptr<Job> job = Remove(entry);
  lock.unlock();
  job->Finish();
  job.reset();  // not under the lock, as it may have a lot to release
  lock.lock();
}

// Wakes up to `count` sleeping threads for the steps of a job.
void WorkerPool::Wake(size_t count, const Entry& entry) {
  for (const auto& worker : workers_) {
    if (count == 0) return;
    if (!worker->asleep || !Takes(*worker, entry)) continue;
    worker->asleep = false;
    worker->wake.notify_one();
    --count;
  }
}

std::unique_ptr<Job> WorkerPool::Remove(const Entry& entry) {
  const auto it = std::ranges::find(jobs_, &entry, &std::unique_ptr<Entry>::get);
  std::unique_ptr<Job> job = std::move((*it)->job);
  jobs_.erase(it);
  return job;
}

}  // namespace trawl
