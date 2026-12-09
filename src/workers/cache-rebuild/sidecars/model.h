#pragma once
#include "core/family.h"
#include "llvm/Support/JSON.h"
#include <string>

namespace sidecars {
llvm::json::Object imageRecord(const cache::Family &,
                               const cache::ImageEntry &);
}
namespace intake {
std::string encodeMap(const llvm::json::Object &);
std::string encodeAtlas(const std::string &uuid, const llvm::json::Value &tree);
} // namespace intake
