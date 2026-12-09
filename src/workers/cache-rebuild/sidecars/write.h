#pragma once
#include "../intake.h"

namespace intake {
// Own links created by this invocation until the terminal event succeeds.
class FamilyCopies {
  std::vector<fs::path> published;
public:
  ~FamilyCopies();
  size_t copy(const fs::path &family, bool hashOnCopy = true);
  void addSidecar(const fs::path &name, std::string_view data);
  void accept() { published.clear(); }
};
}
