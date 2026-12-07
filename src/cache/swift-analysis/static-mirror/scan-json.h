#pragma once
// JSON bridge to upstream Swift Static Mirror. No local Swift ABI decoder.
#include "swift/StaticMirror/BinaryScanningTool.h"
#include "llvm/Support/JSON.h"
#include "llvm/Support/FormatVariadic.h"
#include "llvm/Support/raw_ostream.h"

using namespace llvm;
using namespace swift::reflection;

static std::string text(StringRef s) {
  return json::isUTF8(s) ? s.str() : json::fixUTF8(s);
}

static json::Object alias(const TypeAliasInfo &a) {
  return json::Object{{"name", text(a.TypeAliasName)},
          {"mangled", text(a.SubstitutedTypeMangledName)},
          {"type", text(a.SubstitutedTypeFullyQualifiedName)},
          {"diagnostic", text(a.SubstitutedTypeDiagnosticPrintName)}};
}

// Every name in the images' __swift5_typeref sections: the type expressions an image's code and metadata name
// statically (field and associated types, demangling caches of __swift_instantiateConcreteTypeFromMangledName,
// generic requirements, captures). Each is read and demangled through the reader, so symbolic references resolve
// to their context descriptors, then remangled without them. A section may hold other data between names (a 0xff
// byte starts a non-name record); a run of bytes that is not a mangling is skipped. "info" is the index of the
// image's reflection sections in the order the images were added.
// A node the remangler cannot spell without the image: a symbolic reference the reader kept as such (an opaque
// type's descriptor, an accessor function, an extended existential shape, an Objective-C protocol).
static bool keepsSymbolicReference(swift::Demangle::NodePointer node) {
  auto kind = llvm::StringRef(swift::Demangle::getNodeKindString(node->getKind()));
  if (kind.contains("SymbolicReference") || kind == "AccessorFunctionReference") return true;
  for (auto child : *node)
    if (keepsSymbolicReference(child)) return true;
  return false;
}

inline json::Array typeReferences(TypeRefBuilder &builder) {
  json::Array rows;
  const auto &infos = builder.getReflectionInfos();
  for (size_t index = 0; index < infos.size(); ++index) {
    auto start = infos[index].TypeReference.startAddress();
    size_t size = infos[index].TypeReference.size();
    auto *bytes = static_cast<const uint8_t *>(start.getLocalBuffer());
    if (!bytes) continue;
    size_t i = 0;
    while (i < size) {
      if (!bytes[i]) { ++i; continue; }
      size_t begin = i;
      bool name = true;
      while (i < size && bytes[i]) {
        uint8_t b = bytes[i];
        if (b <= 0x17) i += 5;                         // relative symbolic reference
        else if (b <= 0x1f) i += 9;                    // absolute symbolic reference
        else { name &= b > 0x20 && b < 0x7f; ++i; }
      }
      if (!name || i > size) continue;
      json::Object row{{"info", int64_t(index)}, {"offset", int64_t(begin)}};
      auto ref = builder.readTypeRef(start.atByteOffset(begin).getRemoteAddress());
      auto *node = ref ? builder.demangleTypeRef(ref) : nullptr;
      if (!node) {
        row["state"] = "unresolved";
      } else if (keepsSymbolicReference(node)) {
        row["state"] = "symbolic";
        row["type"] = text(swift::Demangle::nodeToString(node));
      } else {
        auto mangled = swift::Demangle::mangleNode(node);
        row["type"] = text(swift::Demangle::nodeToString(node));
        if (mangled.isSuccess()) {
          row["state"] = "decoded";
          row["mangled"] = text(swift::Demangle::dropSwiftManglingPrefix(mangled.result()));
        } else {
          row["state"] = "unmangled";
          row["error"] = int64_t(mangled.error().code);
        }
      }
      rows.push_back(std::move(row));
    }
  }
  return rows;
}

inline json::Object reflectionJSON(const FieldTypeCollectionResult &fields,
                                   const AssociatedTypeCollectionResult &associated,
                                   const ConformanceCollectionResult &conformances,
                                   const char *architecture) {
  json::Array fs, ats, cs, errors;
  for (const auto &f : fields.FieldInfos) {
    json::Array properties, cases;
    for (const auto &p : f.Properties) {
      // Failed symbolic references can contain arbitrary bytes, not a mangling.
      bool resolved = !p.TypeFullyQualifiedName.empty();
      properties.push_back(json::Object{
          {"name", text(p.Label)}, {"type", text(p.TypeFullyQualifiedName)},
          {"mangled", resolved ? json::Value(text(p.TypeMangledName)) : json::Value(nullptr)},
          {"state", resolved ? "decoded" : "unresolved"},
          {"diagnostic", text(p.TypeDiagnosticPrintName)}});
    }
    for (const auto &c : f.EnumCases) cases.push_back(text(c.Label));
    fs.push_back(json::Object{{"mangled", text(f.MangledTypeName)},
                             {"type", text(f.FullyQualifiedName)},
                             {"properties", std::move(properties)},
                             {"enum_cases", std::move(cases)}});
  }
  for (const auto &a : associated.AssociatedTypeInfos) {
    json::Array aliases;
    for (const auto &t : a.AssociatedTypes) {
      auto row = alias(t.SubstitutionInfo);
      json::Array protocols, sameTypes;
      for (const auto &p : t.OpaqueTypeProtocolConformanceRequirements)
        protocols.push_back(text(p));
      for (const auto &s : t.OpaqueTypeSameTypeRequirements)
        sameTypes.push_back(alias(s));
      row["opaque_protocol_requirements"] = std::move(protocols);
      row["opaque_same_type_requirements"] = std::move(sameTypes);
      aliases.push_back(std::move(row));
    }
    ats.push_back(json::Object{{"mangled", text(a.MangledTypeName)},
                              {"type", text(a.FullyQualifiedName)},
                              {"protocol", text(a.ProtocolFullyQualifiedName)},
                              {"aliases", std::move(aliases)}});
  }
  for (const auto &c : conformances.Conformances)
    cs.push_back(json::Object{{"mangled", text(c.MangledTypeName)},
                             {"type", text(c.TypeName)},
                             {"protocol", text(c.ProtocolName)}});
  for (const auto *es : {&fields.Errors, &associated.Errors, &conformances.Errors})
    for (const auto &e : *es) errors.push_back(text(e));
  json::Object result{{"schema", 1}, {"architecture", architecture},
                      {"fields", std::move(fs)},
                      {"associated_types", std::move(ats)},
                      {"conformances", std::move(cs)},
                      {"errors", std::move(errors)}};
  return result;
}
