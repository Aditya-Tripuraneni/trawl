#include "plan_check.h"

#include <algorithm>
#include <cstdint>
#include <string>
#include <vector>

#include "absl/strings/ascii.h"
#include "absl/strings/match.h"

namespace trawl::validation {
namespace {

std::vector<uint32_t> TrigramsOf(std::string_view text) {
  const std::string lower = absl::AsciiStrToLower(text);
  const auto byte = [&](size_t i) { return uint32_t{static_cast<unsigned char>(lower[i])}; };
  std::vector<uint32_t> out;
  for (size_t i = 0; i + 2 < lower.size(); ++i) out.push_back(byte(i) << 16 | byte(i + 1) << 8 | byte(i + 2));
  std::sort(out.begin(), out.end());
  return out;
}

bool Satisfies(const TrigramQuery& query, const std::vector<uint32_t>& trigrams) {
  const auto has = [&](uint32_t t) { return std::binary_search(trigrams.begin(), trigrams.end(), t); };
  const auto holds = [&](const TrigramQuery& sub) { return Satisfies(sub, trigrams); };
  switch (query.op) {
    case TrigramQuery::Op::kAll:
      return true;
    case TrigramQuery::Op::kNone:
      return false;
    case TrigramQuery::Op::kAnd:
      return std::all_of(query.trigrams.begin(), query.trigrams.end(), has) &&
             std::all_of(query.subs.begin(), query.subs.end(), holds);
    case TrigramQuery::Op::kOr:
      return std::any_of(query.trigrams.begin(), query.trigrams.end(), has) ||
             std::any_of(query.subs.begin(), query.subs.end(), holds);
  }
  return false;
}

bool HasLiteral(const RequiredLiterals& literals, std::string_view text) {
  return literals.empty() || std::any_of(literals.any_of.begin(), literals.any_of.end(), [&](const std::string& s) {
           return literals.ignore_case ? absl::StrContains(absl::AsciiStrToLower(text), absl::AsciiStrToLower(s))
                                       : absl::StrContains(text, s);
         });
}

}  // namespace

bool HasExoticLetter(std::string_view text) {
  return absl::StrContains(text, "\u212A") || absl::StrContains(text, "\u017F");
}

bool FitsSomewhere(const Window& window, std::string_view text) {
  // The obvious way, and not WindowFinder, which could be wrong itself.
  for (size_t at = 0; at + window.size() <= text.size(); ++at) {
    size_t i = 0;
    while (i < window.size() && window[i].Contains(static_cast<unsigned char>(text[at + i]))) ++i;
    if (i == window.size()) return true;
  }
  return false;
}

bool PlanAdmits(const Plan& plan, std::string_view text) {
  if (plan.folds_case && HasExoticLetter(text)) return true;
  return Satisfies(plan.query, TrigramsOf(text)) && HasLiteral(plan.literals, text) &&
         FitsSomewhere(plan.window.window, text);
}

}  // namespace trawl::validation
