#pragma once
#include "../intake.h"

namespace intake {
// Materialize the canonical SWC1 input consumed by Apple's conformance writer.
std::map<std::string, std::string> swiftRows(const fs::path &source,
                                             const std::string &expected);
std::string canonicalSwiftRows(const Bytes &bytes, bool reportProgress);
std::map<std::string, std::string> scanSwift(const fs::path &source,
                                            const std::string &expected);
} // namespace intake
