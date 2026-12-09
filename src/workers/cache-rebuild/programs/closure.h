#pragma once
#include "../intake.h"
namespace intake {
std::map<std::string, std::string> programClosure(const fs::path &source,
                                                  const std::string &expected);
}
