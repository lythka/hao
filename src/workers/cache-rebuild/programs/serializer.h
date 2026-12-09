#pragma once
#include "../intake.h"
namespace intake {
std::map<std::string, std::string>
serializerInputs(const fs::path &manifest, const std::string &sha,
                 const fs::path &root, const fs::path &directory, bool batch);
}
