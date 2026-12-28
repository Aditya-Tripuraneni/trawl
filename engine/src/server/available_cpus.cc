#include "server/available_cpus.h"

#include <algorithm>
#include <cstdint>
#include <fstream>
#include <thread>

namespace trawl {

size_t AvailableCpus(const std::string& cgroup) {
  const size_t cores = std::max(1u, std::thread::hardware_concurrency());
  // Two CPUs are written as "200000 100000": how long the container may run in
  // each period, added up over its threads, in microseconds. Without a limit
  // the first word is "max". Outside Linux there is no such file.
  std::ifstream file(cgroup + "/cpu.max");
  uint64_t quota = 0;
  uint64_t period = 0;
  if (!(file >> quota >> period) || quota == 0 || period == 0) return cores;
  return std::min<size_t>(cores, (quota + period - 1) / period);
}

}  // namespace trawl
