#include "core/builder.h"
#include "core/postings.h"
#include "core/segment.h"
namespace trawl {
void EncodePostings(std::span<const uint32_t>, std::string*) {}
PostingCursor::PostingCursor(std::string_view, uint32_t) {}
void PostingCursor::Seek(uint32_t) {}
void PostingCursor::LoadBlock(uint32_t) {}
absl::StatusOr<std::shared_ptr<const Segment>> Segment::Open(const std::string&) { return absl::UnimplementedError(""); }
Segment::~Segment() = default;
DocView Segment::doc(uint32_t) const { return {}; }
std::optional<PostingCursor> Segment::Find(uint32_t) const { return {}; }
uint32_t Segment::Frequency(uint32_t) const { return 0; }
SegmentStats Segment::stats() const { return {}; }
absl::StatusOr<std::unique_ptr<SegmentBuilder>> SegmentBuilder::Create(const std::string&) { return absl::UnimplementedError(""); }
SegmentBuilder::~SegmentBuilder() = default;
absl::Status SegmentBuilder::Add(std::string_view, std::string_view, std::string_view) { return absl::UnimplementedError(""); }
absl::Status SegmentBuilder::Finish() { return absl::UnimplementedError(""); }
}
