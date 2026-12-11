// Shared upstream Swift type resolution for object-file and memory-view readers.
#pragma once
#include "swift/Demangling/Demangle.h"
#include "swift/RemoteInspection/TypeRefBuilder.h"
#include "llvm/Support/JSON.h"

inline llvm::json::Object resolveSwiftType(swift::reflection::TypeRefBuilder &builder,
                                          llvm::StringRef name) {
  using namespace swift;
  using namespace llvm;
    Demangle::Demangler dem;
    json::Object row{{"input", name.str()}};
    auto *node = dem.demangleType(name);
    if (!node) {
      row["error"] = "upstream demangler rejected type";
    } else {
      auto decoded = Demangle::decodeMangledType(builder, node);
      if (decoded.isError()) {
        char *message = decoded.getError()->copyErrorString();
        row["error"] = std::string(message);
        decoded.getError()->freeErrorString(message);
      } else {
        auto *type = decoded.getType();
        auto mangled = type->mangle(dem);
        row["concrete"] = type->isConcrete();
        row["display"] = Demangle::nodeToString(type->getDemangling(dem));
        if (mangled) row["mangled"] = Demangle::dropSwiftManglingPrefix(*mangled).str();
        else row["error"] = "upstream could not remangle resolved type";
      }
    }
    return row;
}
