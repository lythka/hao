// The disk and MemoryReader frontends share the same upstream JSON projection.
#include "scan-json.h"
#include "swift/StaticMirror/ObjectFileContext.h"
#include "llvm/Object/MachOUniversal.h"

using namespace llvm::object;
using namespace swift::static_mirror;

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
  // The type references need the reader's builder, which the scanning tool keeps private: a second context over
  // the same slices (as swift-type-resolve makes one).
  std::vector<OwningBinary<Binary>> binaries;
  std::vector<std::unique_ptr<ObjectFile>> slices;
  std::vector<const ObjectFile *> objects;
  for (const auto &path : paths) {
    auto binary = unwrap(createBinary(path));
    const auto *object = dyn_cast<ObjectFile>(binary.getBinary());
    if (!object) {
      auto *fat = cast<MachOUniversalBinary>(binary.getBinary());
      slices.push_back(unwrap(fat->getMachOObjectForArch(argv[1])));
      object = slices.back().get();
    }
    objects.push_back(object);
    binaries.push_back(std::move(binary));
  }
  auto context = swift::static_mirror::makeReflectionContextForObjectFiles(objects, SWIFT_OBJC_INTEROP);
  result["type_references"] = typeReferences(context->Builder);
  outs() << formatv("{0:2}\n", json::Value(std::move(result)));
}
