// The disk and MemoryReader frontends share the same upstream JSON projection.
#include "scan-json.h"

int main(int argc, char **argv) {
  if (argc < 3) {
    errs() << "usage: swift-static-scan ARCH BINARY [BINARY ...]\n";
    return 2;
  }
  std::vector<std::string> paths(argv + 2, argv + argc);
  swift::static_mirror::BinaryScanningTool scanner(paths, argv[1]);
  auto fields = scanner.collectAllFieldTypes();
  auto associated = scanner.collectAllAssociatedTypes();
  auto conformances = scanner.collectConformances({});
  auto result = reflectionJSON(fields, associated, conformances, argv[1]);
  outs() << formatv("{0:2}\n", json::Value(std::move(result)));
}
