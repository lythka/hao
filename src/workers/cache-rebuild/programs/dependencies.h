#pragma once
#include "../intake.h"
namespace intake {
void selectIntelSlice(File &);
// [[[install name, weak], ...], [rpath, ...]] of the x86_64 slice of F (refuses another kind of file).
json::Array dependencies(File &f);
std::map<std::string, std::string> programDependencies(const fs::path &,
                                                       const std::string &);
} // namespace intake
