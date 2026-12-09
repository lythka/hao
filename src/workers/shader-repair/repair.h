#pragma once
#include "container.h"
namespace shader {
Bytes repair(View bitcode, const std::vector<Entry> &entries,
             const std::string &profile);
}
