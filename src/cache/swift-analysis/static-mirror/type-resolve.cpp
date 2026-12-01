// Resolve opaque/generic expressions using upstream Swift and supplied images.
#include "swift/Demangling/Demangle.h"
#include "swift/RemoteInspection/TypeRef.h"
#include "swift/RemoteInspection/TypeRefBuilder.h"
#include "swift/StaticMirror/ObjectFileContext.h"
#include "llvm/Object/MachOUniversal.h"
#include "llvm/Support/JSON.h"
#include "llvm/Support/FormatVariadic.h"
#include "llvm/Support/raw_ostream.h"
#include <iostream>
#include "resolve-type.h"

using namespace llvm;
using namespace llvm::object;
using namespace swift;
using namespace swift::reflection;
using namespace swift::static_mirror;

int main(int argc, char **argv) {
  if (argc < 3) {
    errs() << "usage: swift-type-resolve ARCH BINARY [BINARY ...]\n";
    return 2;
  }
  std::vector<OwningBinary<Binary>> binaries;
  std::vector<std::unique_ptr<ObjectFile>> slices;
  std::vector<const ObjectFile *> objects;
  for (int i = 2; i < argc; ++i) {
    auto binary = unwrap(createBinary(argv[i]));
    const auto *object = dyn_cast<ObjectFile>(binary.getBinary());
    if (!object) {
      auto *fat = cast<MachOUniversalBinary>(binary.getBinary());
      slices.push_back(unwrap(fat->getMachOObjectForArch(argv[1])));
      object = slices.back().get();
    }
    objects.push_back(object);
    binaries.push_back(std::move(binary));
  }
  auto context = makeReflectionContextForObjectFiles(objects, SWIFT_OBJC_INTEROP);
  std::string line;
  while (std::getline(std::cin, line)) {
    auto input = json::parse(line);
    if (!input) { errs() << toString(input.takeError()) << "\n"; return 2; }
    auto name = input->getAsString();
    if (!name) { errs() << "expected a JSON string\n"; return 2; }
    auto row = resolveSwiftType(context->Builder, *name);
    outs() << formatv("{0}\n", json::Value(std::move(row)));
  }
}
