#pragma once
#include "../intake.h"
namespace intake {
std::map<std::string, std::string> programInventory(const fs::path &,
                                                    const std::string &);
// {"rows": {path: {path, cdhash, check_cdhash, offset, size, keys}}, "keys": {trie key: path}} of a cache's
// program pool and its trie.
json::Object programInventoryOf(llvm::ArrayRef<uint8_t> pool, llvm::ArrayRef<uint8_t> trie);
}
