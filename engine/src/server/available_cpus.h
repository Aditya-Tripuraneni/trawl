#pragma once

#include <cstddef>
#include <string>

namespace trawl {

// How many threads can run at the same time: one per core, or fewer in a
// container that is limited to a share of the machine. More threads than that
// would only be paused by the kernel, in the middle of whatever they are doing.
//
// `cgroup` is where Linux keeps the limits of a container (cgroup version 2).
size_t AvailableCpus(const std::string& cgroup = "/sys/fs/cgroup");

}  // namespace trawl
