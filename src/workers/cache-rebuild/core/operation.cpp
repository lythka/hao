#include "operation.h"

namespace cache {

static const Operation *&head() {
  static const Operation *first = nullptr; // made on first use: registration runs before main, in any order
  return first;
}

Operation::Operation(const char *n, int (*r)()) : name(n), run(r), next(head()) { head() = this; }

const Operation *findOperation(std::string_view name) {
  for (const Operation *o = head(); o; o = o->next)
    if (name == o->name)
      return o;
  return nullptr;
}

} // namespace cache
