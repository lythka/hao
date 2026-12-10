#pragma once
#include "../core/family.h"
#include "../core/json.h"
#include "../intake.h"
#include <functional>
namespace intake {
std::map<std::string, std::string> programClosure(const fs::path &source,
                                                  const std::string &expected);
// The closure of PROGRAMS through FAMILY in one process: every path met that is not a cache image, in the order met.
// FACTS gives a path's [[[install name, weak], ...], [rpath, ...]], or null when the views do not have it.
std::vector<std::string>
closureFiles(const cache::Family &family, const std::vector<std::string> &programs,
             const std::function<cache::json::Value(const std::string &)> &facts);
}
