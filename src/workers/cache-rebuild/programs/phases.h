#pragma once
#include "../metadata/swift_rows.h"
#include "dependencies.h"
#include "closure.h"
#include "hao_worker.h"
#include "inventory.h"
#include "serializer.h"
#include <functional>
#include <optional>

namespace intake {
struct LookupPhase {
  const char *id;
  const char *unit;
  std::function<std::map<std::string, std::string>(const fs::path &,
                                                   const std::string &)>
      run;
};
inline std::optional<LookupPhase> lookupPhase(const std::string &operation) {
  if (operation == "swift-conformance-scan")
    return LookupPhase{"swift-conformance", "images", scanSwift};
  if (operation == "swift-conformance-rows")
    return LookupPhase{"swift-conformance", "rows", swiftRows};
  if (operation == "program-closure")
    return LookupPhase{"program-inputs", "programs", programClosure};
  if (operation == "program-inventory")
    return LookupPhase{"program-inputs", "programs", programInventory};
  if (operation == "program-dependencies")
    return LookupPhase{"program-inputs", "programs", programDependencies};
  if (operation == "serializer-inputs") {
    std::string root = hao_req_string("root"),
                directory = hao_req_string("directory");
    auto batch = hao_req_int_or("batch", 0);
    return LookupPhase{"loader-serializer", "bytes",
                       [root, directory, batch](const fs::path &capture,
                                                const std::string &sum) {
                         require(batch == 0 || batch == 1, "serializer-batch");
                         return serializerInputs(capture, sum, root, directory,
                                                 batch == 1);
                       }};
  }
  return std::nullopt;
}
} // namespace intake
