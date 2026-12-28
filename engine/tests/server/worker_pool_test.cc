#include "server/worker_pool.h"

#include <atomic>
#include <future>

#include "gtest/gtest.h"

namespace trawl {
namespace {

TEST(WorkerPool, FinishesAcceptedWorkBeforeStopping) {
  std::atomic<int> ran = 0;
  {
    WorkerPool pool(3, 1000);
    for (int i = 0; i < 500; ++i) ASSERT_TRUE(pool.TrySubmit([&] { ++ran; }));
  }
  EXPECT_EQ(ran, 500);
}

TEST(WorkerPool, RefusesWorkOnceTheQueueIsFull) {
  std::promise<void> started;
  std::promise<void> release;
  const std::shared_future<void> released = release.get_future().share();
  std::atomic<int> ran = 0;
  {
    WorkerPool pool(1, 2);
    ASSERT_TRUE(pool.TrySubmit([&] {
      started.set_value();
      released.wait();
    }));
    started.get_future().wait();
    EXPECT_TRUE(pool.TrySubmit([&] { ++ran; }));
    EXPECT_TRUE(pool.TrySubmit([&] { ++ran; }));
    EXPECT_FALSE(pool.TrySubmit([&] { ++ran; }));
    release.set_value();
  }
  EXPECT_EQ(ran, 2);
}

TEST(WorkerPool, TrySubmitIfIdleNeedsAFreeThread) {
  std::promise<void> started;
  std::promise<void> release;
  const std::shared_future<void> released = release.get_future().share();
  WorkerPool pool(1, 100);
  ASSERT_TRUE(pool.TrySubmit([&] {
    started.set_value();
    released.wait();
  }));
  started.get_future().wait();
  EXPECT_FALSE(pool.TrySubmitIfIdle([] {})) << "the only thread is busy";
  release.set_value();
  std::promise<void> ran;
  while (!pool.TrySubmitIfIdle([&] { ran.set_value(); })) std::this_thread::yield();
  ran.get_future().wait();
}

}  // namespace
}  // namespace trawl
