// The worker's operations. Each phase is one operation with a file of its own; it registers itself, so adding a
// phase changes neither main.cpp nor another agent's folder:
//
//     static int run() { ...hao_req_string("plan")...; return hao_done(); }
//     static cache::Operation operation("emit", run);
#pragma once
#include <string_view>

namespace cache {

struct Operation {
  const char *name;
  int (*run)(); // reads its request with hao_req_*, sends plan, phases and result; returns the exit code
  const Operation *next;
  Operation(const char *name, int (*run)());
};
// The operation the request names, or null.
const Operation *findOperation(std::string_view name);

} // namespace cache
