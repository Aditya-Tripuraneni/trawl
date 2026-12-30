#include "server/worker_pool.h"

#include <atomic>
#include <barrier>
#include <chrono>
#include <functional>
#include <future>
#include <memory>
#include <string>
#include <thread>
#include <utility>
#include <vector>

#include "gtest/gtest.h"

namespace trawl {
namespace {

// A job made of functions; those left out do nothing.
struct TestJob final : Job {
  size_t steps = 0;
  std::function<void()> on_start = [] {};
  std::function<bool(size_t)> on_step = [](size_t) { return true; };
  std::function<void()> on_finish = [] {};
  std::function<bool()> is_stopped = [] { return false; };

  size_t Start() override {
    on_start();
    return steps;
  }
  bool Step(size_t i) override { return on_step(i); }
  void Finish() override { on_finish(); }
  bool Stopped() const override { return is_stopped(); }
};

// Occupies the only thread of a pool until told to let go, so that a test can
// line up jobs behind it.
class Blocker {
 public:
  explicit Blocker(WorkerPool& pool) {
    auto job = std::make_unique<TestJob>();
    job->on_start = [signals = signals_] {
      signals->started.set_value();
      signals->release.get_future().wait();
    };
    EXPECT_TRUE(pool.TrySubmit(std::move(job)));
    signals_->started.get_future().wait();
  }
  void Release() { signals_->release.set_value(); }

 private:
  // Shared with the job, which may still be using them when the test is over.
  struct Signals {
    std::promise<void> started;
    std::promise<void> release;
  };
  const std::shared_ptr<Signals> signals_ = std::make_shared<Signals>();
};

// Adds `name` to `log` with every step, each of which takes a whole turn. Needs
// a pool with a single thread.
std::unique_ptr<TestJob> Logged(std::string& log, char name, size_t steps) {
  auto job = std::make_unique<TestJob>();
  job->steps = steps;
  job->on_step = [&log, name](size_t) {
    std::this_thread::sleep_for(WorkerPool::kTurn);
    log += name;
    return true;
  };
  return job;
}

TEST(WorkerPool, FinishesAcceptedWorkBeforeStopping) {
  std::atomic<int> steps = 0;
  std::atomic<int> finished = 0;
  {
    WorkerPool pool({3, 1}, 1000);
    for (size_t i = 0; i < 500; ++i) {
      auto job = std::make_unique<TestJob>();
      job->steps = i % 5;
      job->on_step = [&](size_t) { return ++steps > 0; };
      job->on_finish = [&] { ++finished; };
      ASSERT_TRUE(pool.TrySubmit(std::move(job)));
    }
  }
  EXPECT_EQ(steps, 1000);
  EXPECT_EQ(finished, 500);
}

TEST(WorkerPool, FinishesALargeJobEvenIfOnlyAThreadForSmallOnesIsLeft) {
  std::string log;
  {
    WorkerPool pool({.for_any_job = 0, .for_small_jobs = 1}, 10);
    ASSERT_TRUE(pool.TrySubmit(Logged(log, 'L', 5 * WorkerPool::kSmallJob)));
  }
  EXPECT_EQ(log.size(), 5 * WorkerPool::kSmallJob);
}

TEST(WorkerPool, RefusesJobsWhenTooManyAreWaiting) {
  std::atomic<int> finished = 0;
  const auto job = [&] {
    auto j = std::make_unique<TestJob>();
    j->steps = 10;  // steps do not count as jobs
    j->on_finish = [&] { ++finished; };
    return j;
  };
  {
    WorkerPool pool({1, 0}, 2);
    Blocker blocker(pool);
    EXPECT_TRUE(pool.TrySubmit(job()));
    EXPECT_TRUE(pool.TrySubmit(job()));
    EXPECT_FALSE(pool.TrySubmit(job()));
    blocker.Release();
  }
  EXPECT_EQ(finished, 2);
}

TEST(WorkerPool, SharesTheStepsOfOneJobAmongAllThreads) {
  constexpr int kThreads = 4;
  std::barrier<> all_running(kThreads);  // hangs unless every thread takes a step
  std::vector<std::atomic<int>> done(kThreads);
  std::promise<void> finished;
  WorkerPool pool({kThreads, 0}, 0);
  auto job = std::make_unique<TestJob>();
  job->steps = kThreads;
  job->on_step = [&](size_t i) {
    all_running.arrive_and_wait();
    ++done[i];
    return true;
  };
  job->on_finish = [&] {
    for (const auto& times : done) EXPECT_EQ(times, 1);
    finished.set_value();
  };
  ASSERT_TRUE(pool.TrySubmit(std::move(job)));
  finished.get_future().wait();
}

TEST(WorkerPool, SmallJobsGoFirst) {
  std::string log;
  {
    WorkerPool pool({1, 0}, 10);
    Blocker blocker(pool);
    ASSERT_TRUE(pool.TrySubmit(Logged(log, 'L', 50)));
    ASSERT_TRUE(pool.TrySubmit(Logged(log, 'm', 5)));
    ASSERT_TRUE(pool.TrySubmit(Logged(log, 's', 1)));
    blocker.Release();
  }
  ASSERT_EQ(log.size(), 56u);
  // The large one gets a turn now and then, as it is the oldest.
  EXPECT_LE(log.find('s'), 2u) << log;
  EXPECT_LE(log.rfind('m'), 10u) << log;
}

TEST(WorkerPool, SmallJobDoesNotWaitForALargeOneToEnd) {
  std::string log;
  std::promise<void> finished;
  WorkerPool pool({1, 0}, 10);
  auto large = std::make_unique<TestJob>();
  large->steps = 50;
  large->on_step = [&](size_t i) {
    std::this_thread::sleep_for(WorkerPool::kTurn);
    log += 'L';
    if (i == 20) {
      EXPECT_TRUE(pool.TrySubmit(Logged(log, 's', 1)));
    }
    return true;
  };
  large->on_finish = [&] { finished.set_value(); };
  ASSERT_TRUE(pool.TrySubmit(std::move(large)));
  finished.get_future().wait();
  EXPECT_EQ(log.size(), 51u);
  EXPECT_LE(log.find('s'), 23u) << log;
}

TEST(WorkerPool, KeepsAThreadFreeForSmallJobs) {
  std::promise<void> large_running;
  std::promise<void> small_done;
  const std::shared_future<void> small_is_done = small_done.get_future().share();
  WorkerPool pool({.for_any_job = 1, .for_small_jobs = 1}, 10);
  auto large = std::make_unique<TestJob>();
  large->steps = 10 * WorkerPool::kSmallJob;
  large->on_step = [&](size_t i) {
    if (i == 0) large_running.set_value();
    EXPECT_EQ(small_is_done.wait_for(std::chrono::seconds(10)), std::future_status::ready);
    return small_is_done.wait_for(std::chrono::seconds(0)) == std::future_status::ready;
  };
  ASSERT_TRUE(pool.TrySubmit(std::move(large)));
  large_running.get_future().wait();

  auto small = std::make_unique<TestJob>();
  small->steps = WorkerPool::kSmallJob;
  small->on_finish = [&] { small_done.set_value(); };
  ASSERT_TRUE(pool.TrySubmit(std::move(small)));
  small_is_done.wait();
}

TEST(WorkerPool, AStreamOfSmallJobsDoesNotStarveALargeOne) {
  constexpr size_t kLargeSteps = 20;
  std::atomic<bool> large_done = false;
  std::atomic<size_t> small_jobs = 0;
  std::promise<void> stream_over;
  std::function<void()> submit;
  WorkerPool pool({1, 0}, 10);
  Blocker blocker(pool);
  auto large = std::make_unique<TestJob>();
  large->steps = kLargeSteps;
  large->on_step = [](size_t) {
    std::this_thread::sleep_for(WorkerPool::kTurn);
    return true;
  };
  large->on_finish = [&] { large_done = true; };
  ASSERT_TRUE(pool.TrySubmit(std::move(large)));

  // Each small job is followed by another, so there is always one waiting.
  submit = [&] {
    auto job = std::make_unique<TestJob>();
    job->steps = 1;
    job->on_step = [&](size_t) {
      if (large_done || ++small_jobs == 10000) {
        stream_over.set_value();
      } else {
        submit();
      }
      return true;
    };
    EXPECT_TRUE(pool.TrySubmit(std::move(job)));
  };
  submit();
  blocker.Release();
  stream_over.get_future().wait();
  EXPECT_TRUE(large_done);
  EXPECT_LE(small_jobs, 10 * kLargeSteps);
}

TEST(WorkerPool, LeavesOutTheRestOfAJobThatReturnsFalse) {
  std::string log;
  {
    WorkerPool pool({1, 0}, 10);
    auto job = Logged(log, 'x', 100);
    job->on_step = [&](size_t i) {
      log += 'x';
      return i < 2;
    };
    job->on_finish = [&] { log += '.'; };
    ASSERT_TRUE(pool.TrySubmit(std::move(job)));
  }
  EXPECT_EQ(log, "xxx.");
}

TEST(WorkerPool, EndsStoppedJobsEarly) {
  std::string log;
  {
    WorkerPool pool({1, 0}, 10);
    Blocker blocker(pool);
    ASSERT_TRUE(pool.TrySubmit(Logged(log, 's', 50)));
    auto stopped = std::make_unique<TestJob>();
    stopped->steps = 100;
    stopped->is_stopped = [] { return true; };
    stopped->on_step = [](size_t) { return false; };
    stopped->on_finish = [&] { log += '.'; };
    ASSERT_TRUE(pool.TrySubmit(std::move(stopped)));
    blocker.Release();
  }
  EXPECT_LE(log.find('.'), 4u) << log;
}

TEST(WorkerPool, FinishesOnceAfterTheLastStep) {
  std::atomic<int> finished = 0;
  {
    WorkerPool pool({3, 1}, 10000);
    for (size_t n = 0; n < 2000; ++n) {
      auto job = std::make_unique<TestJob>();
      auto running = std::make_shared<std::atomic<int>>(0);
      auto over = std::make_shared<std::atomic<bool>>(false);
      job->steps = n % 7;
      job->on_step = [running, over, n](size_t i) {
        ++*running;
        EXPECT_FALSE(*over);
        --*running;
        return n % 3 != 0 || i < 2;  // some stop early
      };
      job->on_finish = [&finished, running, over] {
        EXPECT_EQ(*running, 0);
        EXPECT_FALSE(over->exchange(true));
        ++finished;
      };
      ASSERT_TRUE(pool.TrySubmit(std::move(job)));
    }
  }
  EXPECT_EQ(finished, 2000);
}

}  // namespace
}  // namespace trawl
