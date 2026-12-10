#pragma once
#include "core/family.h"
#include "llvm/Support/JSON.h"
#include <string>

namespace sidecars {
std::pair<std::string, std::string> derive(const std::string &main, unsigned images, unsigned subcaches,
                                           const std::string &exclusions);
// The same for a family already open, with the two exclusion rules in memory.
std::pair<std::string, std::string> derive(const cache::Family &family, const llvm::json::Array &rules);
llvm::json::Object imageRecord(const cache::Family &,
                               const cache::ImageEntry &);
}
namespace intake {
std::string encodeMap(const llvm::json::Object &);
std::string encodeAtlas(const std::string &uuid, const llvm::json::Value &tree);
} // namespace intake
