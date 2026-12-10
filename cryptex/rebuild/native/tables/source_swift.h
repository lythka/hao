#pragma once
#include "core/family.h"
#include "worker.h"
#include "llvm/Support/JSON.h"

namespace tables {
// Read the immutable Swift owner inputs alongside the pinned Objective-C
// family.
llvm::json::Object swiftOwners(const cache::Family &family,
                               worker::Outputs &out);
} // namespace tables
