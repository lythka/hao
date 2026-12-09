#pragma once
#include "../intake.h"
namespace intake {
std::map<std::string, std::string> programInventory(const fs::path &,
                                                    const std::string &);
}
