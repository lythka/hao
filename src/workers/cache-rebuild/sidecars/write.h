#pragma once
#include "../intake.h"

namespace intake {
// Own links created by this invocation until the terminal event succeeds.
class FamilyCopies {
  std::vector<fs::path> published;
public:
  ~FamilyCopies();
  void copy(const fs::path &family);
  void accept() { published.clear(); }
};
}
