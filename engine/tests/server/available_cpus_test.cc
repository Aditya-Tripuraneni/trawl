#include "server/available_cpus.h"

#include <thread>

#include "test_util.h"

namespace trawl {
namespace {

using testing::TempDir;
using testing::WriteFile;

class AvailableCpusTest : public ::testing::Test {
 protected:
  size_t With(const std::string& cpu_max) {
    WriteFile(dir_.file("cpu.max"), cpu_max);
    return AvailableCpus(dir_.file(""));
  }

  const size_t cores_ = std::thread::hardware_concurrency();
  TempDir dir_;
};

TEST_F(AvailableCpusTest, OnePerCoreWithoutALimit) {
  EXPECT_EQ(AvailableCpus(dir_.file("missing")), cores_);
  EXPECT_EQ(With("max 100000\n"), cores_);
}

TEST_F(AvailableCpusTest, RespectsTheLimitOfAContainer) {
  if (cores_ < 2) GTEST_SKIP() << "needs two cores to tell the difference";
  EXPECT_EQ(With("100000 100000\n"), 1u);
  EXPECT_EQ(With("150000 100000\n"), 2u) << "part of a CPU still needs a thread";
  EXPECT_EQ(With("5000 100000\n"), 1u);
}

TEST_F(AvailableCpusTest, NeverMoreThanThereAreCores) { EXPECT_EQ(With("100000000 100000\n"), cores_); }

TEST_F(AvailableCpusTest, IgnoresAFileItCannotRead) {
  for (const char* text : {"", "nonsense", "200000", "0 100000", "200000 0"}) EXPECT_EQ(With(text), cores_) << text;
}

}  // namespace
}  // namespace trawl
