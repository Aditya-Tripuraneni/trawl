// A segment together with its text split into lines.
#pragma once

#include <cstdint>
#include <memory>
#include <string>
#include <string_view>
#include <vector>

#include "absl/status/statusor.h"
#include "core/segment.h"

namespace trawl::validation {

struct Document {
  std::string path;
  std::string content;
};

struct Line {
  uint32_t doc;
  uint32_t number;  // from 1
  std::string_view text;
};

class Corpus {
 public:
  explicit Corpus(std::shared_ptr<const Segment> segment);

  // Writes `documents` to a segment at `path`, opens it, and checks that it
  // gives back exactly what went in.
  static absl::StatusOr<Corpus> Build(const std::string& path, const std::vector<Document>& documents);

  const Segment& segment() const { return *segment_; }
  const std::vector<Line>& lines() const { return lines_; }
  std::vector<Document> Documents() const;

 private:
  std::shared_ptr<const Segment> segment_;
  std::vector<Line> lines_;
};

}  // namespace trawl::validation
