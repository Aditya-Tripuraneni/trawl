#include "cases.h"

#include <cerrno>
#include <fstream>
#include <utility>

#include "absl/status/status.h"
#include "absl/strings/str_cat.h"
#include "google/protobuf/struct.pb.h"
#include "google/protobuf/util/json_util.h"

namespace trawl::validation {
namespace {

absl::StatusOr<Case> ParseCase(const std::string& line) {
  google::protobuf::Value value;
  if (auto s = google::protobuf::util::JsonStringToMessage(line, &value); !s.ok()) return s;
  Case out;
  if (value.has_string_value()) {
    out.pattern = std::move(*value.mutable_string_value());
    return out;
  }
  const auto& list = value.list_value().values();
  if (list.empty()) return absl::InvalidArgumentError("expected a string or an array of strings");
  for (const auto& item : list) {
    if (!item.has_string_value()) return absl::InvalidArgumentError("expected only strings in the array");
    if (&item == &list[0]) {
      out.pattern = item.string_value();
    } else {
      out.texts.push_back(item.string_value());
    }
  }
  return out;
}

}  // namespace

absl::StatusOr<std::vector<Case>> ReadCases(const std::string& path) {
  std::ifstream in(path, std::ios::binary);
  if (!in) return absl::ErrnoToStatus(errno, absl::StrCat("opening ", path));
  std::vector<Case> cases;
  std::string line;
  while (std::getline(in, line)) {
    if (line.empty()) continue;
    auto parsed = ParseCase(line);
    if (!parsed.ok()) {
      return absl::InvalidArgumentError(
          absl::StrCat(path, ", entry ", cases.size() + 1, ": ", parsed.status().message()));
    }
    cases.push_back(*std::move(parsed));
  }
  if (in.bad()) return absl::ErrnoToStatus(errno, absl::StrCat("reading ", path));
  return cases;
}

}  // namespace trawl::validation
