#pragma once
#include "container.h"
namespace shader {
Bytes repair(View bitcode, const std::string &name, bool shared,
             const std::string &profile);
}
