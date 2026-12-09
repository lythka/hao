#pragma once
#include "../intake.h"
namespace intake {
void selectIntelSlice(File &);
std::map<std::string, std::string> programDependencies(const fs::path &,
                                                       const std::string &);
} // namespace intake
