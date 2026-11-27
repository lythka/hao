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
