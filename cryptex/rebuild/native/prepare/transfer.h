// The ObjC transfer plan (objc-transfer.json).
#pragma once
#include "plan.h"
#include <set>

namespace prepare {

// TARGETS are the paths of the cache images that a provider replaces.
json::Value objcTransfer(const Family &family, const std::vector<ProviderInput> &providers, const std::set<std::string> &targets);

} // namespace prepare
