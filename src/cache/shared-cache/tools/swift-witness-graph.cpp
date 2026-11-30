// Record runtime witness constructor keys while the existing recipe helper runs.
// The upstream ABI supplies sizes, conditional keys, and protocol slot kinds.
#include "swift/ABI/Metadata.h"
#include "witness-runtime.h"
#include "inline-hook.h"
#include <cstdio>
#include <dlfcn.h>
#include <map>
#include <mutex>
#include <tuple>
#include <set>
#include <vector>
#include <algorithm>
#include <cstring>
using Word = uintptr_t;
using Descriptor = swift::ProtocolConformanceDescriptor;
using Witness = const Word *(const Descriptor *, const void *, const void *const *);
struct Observation {
  const Word *witness;
  const Descriptor *descriptor;
  const void *type;
  std::vector<Word> arguments;
  unsigned calls;
  bool derived = false;
  bool canonical = true;
};
static Witness *original;
static gpointer implementation;
static InlineHook witnessHook;
static bool internal;
static std::mutex observationsMutex;
static std::map<std::tuple<const Descriptor *, const void *, const Word *>, Observation> observations;
static unsigned long calls, failed;
using ConformingType = const void *(const void *, const Descriptor *);
static ConformingType *conformingType;
static gboolean conformanceSymbol(const GumSymbolDetails *symbol, gpointer) {
  const char *name="_ZN5swift24findConformingSuperclassEPKNS_14TargetMetadataINS_9InProcessEEEPKNS_35TargetProtocolConformanceDescriptorIS1_EE";
  if (!std::strcmp(symbol->name,name)) conformingType=(ConformingType *)symbol->address;
  return TRUE;
}
// Use the same upstream ABI as the witness decoder. These objects already have
// their canonical identity in an image; copying them creates a second identity.
template <typename T> static bool compilerStatic(const swift::Metadata *metadata) {
  auto value = (const T *)metadata;
  return value->isStaticallySpecializedGenericMetadata() &&
         value->isCanonicalStaticallySpecializedGenericMetadata();
}
extern "C" int swift_graph_compiler_static(const void *pointer) {
  auto metadata = (const swift::Metadata *)pointer;
  if (swift::StructMetadata::classof(metadata))
    return compilerStatic<swift::StructMetadata>(metadata);
  if (swift::EnumMetadata::classof(metadata))
    return compilerStatic<swift::EnumMetadata>(metadata);
  if (swift::ClassMetadata::classof(metadata))
    return compilerStatic<swift::ClassMetadata>(metadata);
  return 0;
}
extern "C" unsigned swift_graph_metadata_kind(const void *pointer) {
  return unsigned(((const swift::Metadata *)pointer)->getKind());
}

// swiftlang/swift caab90f7, lib/Demangling/Demangler.cpp,
// makeSymbolicMangledNameStringRef. Keep the upstream symbolic-reference widths;
// strlen truncates relative references containing zero bytes. The helper does
// not otherwise need to link the compiler's full demangler.
static llvm::StringRef symbolicName(const char *base) {
  if (!base) return {};
  auto end=base;
  while (*end!='\0') {
    if (*end>='\x01' && *end<='\x17') end+=sizeof(uint32_t);
    else if (*end>='\x18' && *end<='\x1F') end+=sizeof(void *);
    ++end;
  }
  return {base,size_t(end-base)};
}

// Remote Mirror supplies concrete type arguments. Complete their generic key
// through the same runtime conformance selection used by ordinary Swift code;
// never reuse witness addresses from the observed application process.
extern "C" const char *swift_graph_generic_arguments(
    const void *pointer, const void **arguments, size_t count, size_t capacity) {
  auto descriptor=(const swift::TypeContextDescriptor *)pointer;
  const auto &header=descriptor->getGenericContextHeader();
  if (header.Flags.hasTypePacks() || header.Flags.hasValues())
    return "generic constructor has pack or value parameters";
  if (header.NumParams!=count || header.NumKeyArguments>capacity)
    return "constructor key differs from type arguments";
  for (auto parameter:descriptor->getGenericParams())
    if (!parameter.hasKeyArgument() || parameter.getKind()!=swift::GenericParamKind::Type)
      return "generic constructor has a non-key, pack or value parameter";
  using Resolve = const void *__attribute__((swiftcall)) (const char *,size_t,const void *,const void *const *);
  using Conforms = const void *__attribute__((swiftcall)) (const void *,const void *);
  auto resolve=(Resolve *)dlsym(RTLD_DEFAULT,"swift_getTypeByMangledNameInContext");
  auto conforms=(Conforms *)dlsym(RTLD_DEFAULT,"swift_conformsToProtocol");
  if (!resolve || !conforms) return "generic requirement runtime API unavailable";
  for (const auto &requirement:descriptor->getGenericContext()->getGenericRequirements()) {
    if (!requirement.Flags.hasKeyArgument()) continue;
    if (count>=header.NumKeyArguments || requirement.Flags.isPackRequirement() ||
        requirement.Flags.isValueRequirement() ||
        requirement.getKind()!=swift::GenericRequirementKind::Protocol)
      return "generic key requirement needs another runtime operation";
    auto protocol=requirement.getProtocol();
    if (protocol.isObjC()) return "generic key requirement is an Objective-C protocol";
    auto subject=symbolicName(requirement.Param.get());
    auto type=resolve(subject.data(),subject.size(),descriptor,arguments);
    auto witness=type?conforms(type,protocol.getSwiftProtocol()):nullptr;
    if (!witness) return "generic protocol requirement did not resolve";
    arguments[count++]=witness;
  }
  return count==header.NumKeyArguments ? nullptr : "generic constructor key width differs";
}
static const Word *record(const Descriptor *descriptor, const void *type,
                          const void *const *arguments) {
  // Copy keys before invoking the original; nested calls get their own frame.
  std::vector<Word> copied;
  for (const auto &requirement : descriptor->getConditionalRequirements())
    if (requirement.Flags.hasKeyArgument())
      copied.push_back(arguments ? (Word)arguments[copied.size()] : 0);
  const Word *result = original(descriptor, type, arguments);
  std::lock_guard<std::mutex> guard(observationsMutex);
  calls++;
  if (!result) { failed++; return result; }
  auto key = std::make_tuple(descriptor, type, result);
  auto found = observations.find(key);
  if (found == observations.end())
    observations.emplace(key, Observation{result, descriptor, type, std::move(copied), 1});
  else
    found->second.calls++;
  return result;
}
extern "C" int swift_witness_graph_start() {
  auto witness = dlsym(RTLD_DEFAULT, "swift_getWitnessTable");
  if (!witness) { std::fprintf(stderr, "witness graph: no swift_getWitnessTable\n"); return 1; }
  gum_init_embedded();
  auto module=gum_process_find_module_by_name("libswiftCore.dylib");
  if (!module) { std::fprintf(stderr, "witness graph: libswiftCore not found\n"); return 2; }
  gum_module_enumerate_symbols(module,conformanceSymbol,nullptr);
  g_object_unref(module);
  if (!conformingType) { std::fprintf(stderr, "witness graph: no conforming-type symbol\n"); return 2; }
  implementation = witness_implementation(witness, &internal);
  if (!implementation) { std::fprintf(stderr, "witness graph: implementation not found\n"); return 2; }
  // inline-hook.h, not GumInterceptor: its unwind broker overflows the stack on 27 x86_64.
  return inline_replace(witnessHook, implementation, (gpointer)record, (gpointer *)&original) ? 0 : 3;
}
static void words(const Word *begin, size_t count) {
  std::putchar('[');
  for (size_t i=0;i<count;i++) std::printf("%s%llu",i?",":"",(unsigned long long)begin[i]);
  std::putchar(']');
}
// Associated requirements are memoized in a live witness table. Preserve the
// image's symbolic initializer: a cached metadata pointer is complete only in
// the capture process, and can bypass singleton initialization during replay.
static Word associatedInitializer(const Descriptor *descriptor,
                                   const swift::ProtocolRequirement &requirement,
                                   unsigned index) {
  auto kind=requirement.Flags.getKind();
  if (kind!=swift::ProtocolRequirementFlags::Kind::AssociatedTypeAccessFunction &&
      kind!=swift::ProtocolRequirementFlags::Kind::AssociatedConformanceAccessFunction)
    return 0;
  auto generic=descriptor->getGenericWitnessTable();
  if (!generic) return 0;
  auto pattern=(const Word *)descriptor->getWitnessTablePattern();
  Word value=pattern && index<generic->WitnessTableSizeInWords ? pattern[index] : 0;
  for (auto &witness:descriptor->getResilientWitnesses())
    if (witness.Requirement.get()==&requirement)
      value=(Word)witness.getWitness(requirement.Flags);
  if (!value) value=(Word)requirement.getDefaultImplementation();
  return value & swift::ProtocolRequirementFlags::AssociatedTypeMangledNameBit ? value : 0;
}
extern "C" void swift_witness_graph_finish(int (*capture)(const Word *, unsigned)) {
  auto native=(Witness *)dlsym(RTLD_DEFAULT,"swift_getWitnessTable");
  using Conforms = const Word *__attribute__((swiftcall)) (const void *,const void *);
  auto conforms=(Conforms *)dlsym(RTLD_DEFAULT,"swift_conformsToProtocol");
  // Ordinary lookup can select another imported conformance or a superclass.
  // Keep its actual constructor in the same closure as direct/base witnesses.
  std::set<const void *> types;
  std::set<std::tuple<const Descriptor *,const void *,const Word *>> visited;
  std::map<std::tuple<const Descriptor *,const void *,const Word *>,const Word *> selections;
  auto remember=[&](const Word *table,const Descriptor *descriptor,const void *type,bool derived) {
    std::vector<Word> arguments;
    for (const auto &conditional:descriptor->getConditionalRequirements())
      if (conditional.Flags.hasKeyArgument()) arguments.push_back(table[-1-(int)arguments.size()]);
    bool canonical=native(descriptor,type,(const void *const *)arguments.data())==table;
    std::lock_guard<std::mutex> guard(observationsMutex);
    auto [entry,inserted]=observations.emplace(std::make_tuple(descriptor,type,table),
        Observation{table,descriptor,type,std::move(arguments),0,derived,canonical});
    if (!inserted) {
      entry->second.derived|=derived;
      entry->second.canonical&=canonical;
    }
  };
  for (;;) {
    std::vector<Observation> pending;
    {
      std::lock_guard<std::mutex> guard(observationsMutex);
      for (const auto &[key,row]:observations)
        if (visited.insert(key).second) pending.push_back(row);
    }
    if (pending.empty()) break;
    for (const auto &row:pending) {
      if (types.insert(row.type).second) capture((const Word *)row.type,0);
      unsigned slot=swift::WitnessTableFirstRequirementOffset;
      for (const auto &req:row.descriptor->getProtocol()->getRequirements()) {
        Word pointer=row.witness[slot++];
        if (req.Flags.getKind()!=swift::ProtocolRequirementFlags::Kind::BaseProtocol || !pointer ||
            (pointer & swift::ProtocolRequirementFlags::AssociatedTypeMangledNameBit)) continue;
        auto table=(const Word *)pointer;
        remember(table,(const Descriptor *)table[0],row.type,true);
      }
      auto selected=conforms(row.type,row.descriptor->getProtocol());
      selections.emplace(std::make_tuple(row.descriptor,row.type,row.witness),selected);
      if (selected) {
        auto descriptor=(const Descriptor *)selected[0];
        auto type=conformingType(row.type,descriptor);
        remember(selected,descriptor,type,false);
      }
    }
  }
  inline_revert(witnessHook);
  // Output is deferred so callbacks cannot interleave partial collector JSON rows.
  std::map<std::tuple<const Descriptor *, const void *, const Word *>, Observation> closed;
  {
    std::lock_guard<std::mutex> guard(observationsMutex);
    closed = observations;
  }
  for (const auto &[key, observation] : closed) {
    (void)key;
    const auto *d = observation.descriptor;
    const auto *g = d->getGenericWitnessTable();
    const auto *protocol = d->getProtocol();
    unsigned prefix = g ? g->getWitnessTablePrivateSizeInWords() : 0;
    unsigned count = protocol->NumRequirements + swift::WitnessTableFirstRequirementOffset;
    std::printf("{\"protocol_witness\":%llu,\"descriptor\":%llu,\"type\":%llu,\"protocol\":%llu,\"private_words\":%u,\"public_words\":%u,\"generic\":%s,\"calls\":%u,\"arguments\":",
       (unsigned long long)observation.witness,(unsigned long long)d,
       (unsigned long long)observation.type,(unsigned long long)protocol,prefix,count,g?"true":"false",observation.calls);
    words(observation.arguments.data(),observation.arguments.size());
    std::printf(",\"words\":");words(observation.witness-prefix,prefix+count);
    std::printf(",\"derived_base\":%s,\"canonical\":%s,\"conditional_requirements\":[",observation.derived?"true":"false",observation.canonical?"true":"false");
    bool first=true;
    for (const auto &r:d->getConditionalRequirements()) {
      std::printf("%s{\"kind\":%u,\"key\":%s,\"pack\":%s,\"value\":%s}",first?"":",",
         unsigned(r.Flags.getKind()),r.Flags.hasKeyArgument()?"true":"false",
         r.Flags.isPackRequirement()?"true":"false",r.Flags.isValueRequirement()?"true":"false");
      first=false;
    }
    std::printf("],\"requirements\":[");first=true;
    unsigned index=swift::WitnessTableFirstRequirementOffset;
    for (const auto &r:protocol->getRequirements()) {
      std::printf("%s{\"kind\":%u,\"flags\":%u,\"data\":%s,\"initializer\":%llu}",first?"":",",
         unsigned(r.Flags.getKind()),r.Flags.getIntValue(),r.Flags.isData()?"true":"false",
         (unsigned long long)associatedInitializer(d,r,index++));first=false;
    }
    std::puts("]}");
  }
  for (const auto &[key,selected]:selections) {
    auto [descriptor,type,table]=key;
    std::printf("{\"conformance_lookup\":%llu,\"descriptor\":%llu,\"type\":%llu,\"selected\":%llu}\n",
       (unsigned long long)table,(unsigned long long)descriptor,(unsigned long long)type,(unsigned long long)selected);
  }
  std::printf("{\"witness_graph\":true,\"internal_implementation\":%s,\"calls\":%lu,\"failed\":%lu,\"records\":%zu}\n",internal?"true":"false",calls,failed,closed.size());
  // Other library threads may still exist; Gum's process resources live until exit.
}

// Ordinary metatypes have one instance-type edge and the runtime's immutable
// pointer value-witness table. They have no generic completion state. Export a
// zero padding word before the value-witness header, matching the catalog's
// address point; never copy the adjacent process-local cache-entry storage.
extern "C" int swift_graph_capture_metatype(
    const void *pointer, unsigned depth, int (*capture)(const Word *, unsigned),
    int (*cached)(Word)) {
  auto metadata = (const swift::Metadata *)pointer;
  if (!swift::MetatypeMetadata::classof(metadata)) return -1;
  auto value = (const swift::MetatypeMetadata *)metadata;
  using Constructor = const swift::Metadata *(const swift::Metadata *);
  auto constructor = (Constructor *)dlsym(RTLD_DEFAULT, "swift_getMetatypeMetadata");
  auto instance = value->InstanceType;
  auto witnesses = metadata->getValueWitnesses();
  const char *error = nullptr;
  if (!constructor || !cached((Word)constructor)) error = "metatype constructor is not image-backed";
  else if (!cached((Word)witnesses)) error = "metatype value witnesses are not image-backed";
  else if (constructor(instance) != metadata) error = "noncanonical metatype metadata";
  else if (!cached((Word)instance) && !capture((const Word *)instance, depth+1)) {
    std::printf("{\"node\":%llu,\"status\":\"unsupported\",\"reason\":\"unsupported metatype instance dependency\",\"dependency\":%llu}\n",
                (unsigned long long)pointer, (unsigned long long)instance);
    return 0;
  }
  struct Name { const char *data; size_t length; };
  using GetName = Name __attribute__((swiftcall)) (const void *);
  auto getName = (GetName *)dlsym(RTLD_DEFAULT, "swift_getMangledTypeName");
  Name name = error || !getName ? Name{nullptr,0} : getName(metadata);
  if (!error && (!name.data || !name.length)) error = "metatype name unavailable";
  Dl_info image = {};
  if (!error && !dladdr((const void *)constructor, &image)) error = "metatype constructor owner unavailable";
  if (error) {
    std::printf("{\"node\":%llu,\"status\":\"unsupported\",\"reason\":\"%s\",\"metadata_kind\":%u}\n",
                (unsigned long long)pointer,error,unsigned(metadata->getKind()));
    return 0;
  }
  auto string = [](const char *bytes, size_t size) {
    std::putchar('"');
    for (size_t i=0;i<size;i++) {
      auto c=(unsigned char)bytes[i];
      if (c=='"' || c=='\\') std::printf("\\%c",c);
      else if (c<32) std::printf("\\u%04x",c);
      else std::putchar(c);
    }
    std::putchar('"');
  };
  static_assert(sizeof(swift::MetatypeMetadata) == 2*sizeof(Word), "unsupported metatype ABI extent");
  Word payload[] = {0,(Word)witnesses,(Word)metadata->getKind(),(Word)instance};
  Word key[] = {(Word)constructor,(Word)instance};
  std::printf("{\"node\":%llu,\"status\":\"captured\",\"abi_family\":\"metatype\",\"canonical\":true,\"metadata_kind\":%u,\"name\":",
              (unsigned long long)pointer,unsigned(metadata->getKind()));
  string(name.data,name.length); std::printf(",\"owner\":");
  string(image.dli_fname,std::strlen(image.dli_fname));
  std::printf(",\"key\":"); words(key,2);
  std::printf(",\"full_metadata\":"); words(payload,4);
  std::puts("}");
  return 1;
}

// Objective-C class wrappers (upstream Metadata.cpp, ObjCClassCacheEntry): the
// unknown-object value witnesses, the kind and an image-backed Objective-C class.
// The class is the whole key; swift_getObjCClassMetadata is the constructor and
// the only writer of their map. Export the same zero padding word as a metatype.
extern "C" int swift_graph_capture_objc_wrapper(const void *pointer, int (*cached)(Word)) {
  auto metadata = (const swift::Metadata *)pointer;
  if (!swift::ObjCClassWrapperMetadata::classof(metadata)) return -1;
  auto wrapper = (const swift::ObjCClassWrapperMetadata *)metadata;
  using Constructor = const swift::Metadata *(const void *);
  auto constructor = (Constructor *)dlsym(RTLD_DEFAULT, "swift_getObjCClassMetadata");
  auto cls = (const void *)wrapper->Class;
  auto witnesses = metadata->getValueWitnesses();
  const char *error = nullptr;
  if (!constructor || !cached((Word)constructor)) error = "Objective-C class wrapper constructor is not image-backed";
  else if (!cached((Word)witnesses)) error = "Objective-C class wrapper value witnesses are not image-backed";
  else if (!cls || !cached((Word)cls)) error = "Objective-C class is not image-backed";
  else if (constructor(cls) != metadata) error = "noncanonical Objective-C class wrapper";
  struct Name { const char *data; size_t length; };
  using GetName = Name __attribute__((swiftcall)) (const void *);
  auto getName = (GetName *)dlsym(RTLD_DEFAULT, "swift_getMangledTypeName");
  Name name = error || !getName ? Name{nullptr,0} : getName(metadata);
  if (!error && (!name.data || !name.length)) error = "Objective-C class wrapper name unavailable";
  // The owner is the class's image: replay and verification load it first.
  Dl_info image = {};
  if (!error && (!dladdr(cls, &image) || !image.dli_fname)) error = "Objective-C class owner unavailable";
  if (error) {
    std::printf("{\"node\":%llu,\"status\":\"unsupported\",\"reason\":\"%s\",\"metadata_kind\":%u}\n",
                (unsigned long long)pointer,error,unsigned(metadata->getKind()));
    return 0;
  }
  std::printf("{\"node\":%llu,\"status\":\"captured\",\"abi_family\":\"objc-class-wrapper\",\"canonical\":true,\"metadata_kind\":%u,\"name\":",
              (unsigned long long)pointer,unsigned(metadata->getKind()));
  auto string = [](const char *bytes, size_t size) {
    std::putchar('"');
    for (size_t i=0;i<size;i++) {
      auto c=(unsigned char)bytes[i];
      if (c=='"' || c=='\\') std::printf("\\%c",c);
      else if (c<32) std::printf("\\u%04x",c);
      else std::putchar(c);
    }
    std::putchar('"');
  };
  string(name.data,name.length); std::printf(",\"owner\":");
  string(image.dli_fname,std::strlen(image.dli_fname));
  static_assert(sizeof(swift::ObjCClassWrapperMetadata) == 2*sizeof(Word), "unsupported Objective-C class wrapper ABI extent");
  Word payload[] = {0,(Word)witnesses,(Word)metadata->getKind(),(Word)cls};
  Word key[] = {(Word)constructor,(Word)cls};
  std::printf(",\"key\":"); words(key,2);
  std::printf(",\"full_metadata\":"); words(payload,4);
  std::puts("}");
  return 1;
}

// Existentials (upstream Metadata.cpp, ExistentialCacheEntry): kind, flags,
// protocol count, an optional superclass constraint and the protocol references
// the compiler sorted. swift_getExistentialTypeMetadata is the only writer of
// their map; its arguments are the whole key. The catalog key is the
// constructor entry plus (Any ? 1 : 0) | (superclass ? 2 : 0), then the
// superclass, then the protocol references (an Objective-C one keeps its tag
// bit). A value-witness table the runtime built on the heap (more than one
// opaque or two class witness tables) is exported for copying.
extern "C" int swift_graph_capture_existential(
    const void *pointer, unsigned depth, int (*capture)(const Word *, unsigned), int (*cached)(Word)) {
  auto metadata = (const swift::Metadata *)pointer;
  if (!swift::ExistentialTypeMetadata::classof(metadata)) return -1;
  auto value = (const swift::ExistentialTypeMetadata *)metadata;
  using Constructor = const swift::Metadata *(bool, const swift::Metadata *, size_t, const Word *);
  auto constructor = (Constructor *)dlsym(RTLD_DEFAULT, "swift_getExistentialTypeMetadata");
  bool any = value->Flags.getClassConstraint() == swift::ProtocolClassConstraint::Any;
  auto superclass = value->Flags.hasSuperclassConstraint() ? (const void *)value->getSuperclassConstraint() : nullptr;
  auto count = (unsigned)value->NumProtocols;
  auto protocols = (const Word *)value->getProtocols().data();
  auto witnesses = (const Word *)metadata->getValueWitnesses();
  const char *error = nullptr;
  if (!constructor || !cached((Word)constructor)) error = "existential constructor is not image-backed";
  else if (count + (superclass ? 1 : 0) > 63) error = "existential key exceeds the pointer-table limit";
  for (unsigned i = 0; !error && i < count; i++)
    if (!cached(protocols[i] & ~(Word)1)) error = "existential protocol is not image-backed";
  unsigned witnessWords = 0;
  if (!error && !cached((Word)witnesses)) {
    // Heap tables hold image-backed witness functions and scalar layout.
    witnessWords = (witnesses[10] & 0x200000) ? 14 : 11;
    for (unsigned i = 0; !error && i < witnessWords; i++)
      if ((i < 8 || i > 10) && !cached(witnesses[i])) error = "existential value witness is not image-backed";
  }
  if (!error && constructor(any, (const swift::Metadata *)superclass, count, protocols) != metadata)
    error = "noncanonical existential metadata";
  if (!error && superclass && !cached((Word)superclass) && !capture((const Word *)superclass, depth+1)) {
    std::printf("{\"node\":%llu,\"status\":\"unsupported\",\"reason\":\"unsupported existential superclass dependency\",\"dependency\":%llu}\n",
                (unsigned long long)pointer, (unsigned long long)superclass);
    return 0;
  }
  struct Name { const char *data; size_t length; };
  using GetName = Name __attribute__((swiftcall)) (const void *);
  auto getName = (GetName *)dlsym(RTLD_DEFAULT, "swift_getMangledTypeName");
  Name name = error || !getName ? Name{nullptr,0} : getName(metadata);
  if (!error && (!name.data || !name.length)) error = "existential name unavailable";
  Dl_info image = {};
  if (!error && (!dladdr((const void *)constructor, &image) || !image.dli_fname)) error = "existential constructor owner unavailable";
  if (error) {
    std::printf("{\"node\":%llu,\"status\":\"unsupported\",\"reason\":\"%s\",\"metadata_kind\":%u}\n",
                (unsigned long long)pointer,error,unsigned(metadata->getKind()));
    return 0;
  }
  std::printf("{\"node\":%llu,\"status\":\"captured\",\"abi_family\":\"existential\",\"canonical\":true,\"metadata_kind\":%u,\"name\":",
              (unsigned long long)pointer,unsigned(metadata->getKind()));
  std::putchar('"');
  for (size_t i=0;i<name.length;i++) {
    auto c=(unsigned char)name.data[i];
    if (c=='"' || c=='\\') std::printf("\\%c",c);
    else if (c<32) std::printf("\\u%04x",c);
    else std::putchar(c);
  }
  std::printf("\",\"owner\":\"%s\"", image.dli_fname);
  static_assert(sizeof(swift::ExistentialTypeMetadata) == 2*sizeof(Word), "unsupported existential ABI extent");
  std::vector<Word> key{(Word)constructor + (any ? 1 : 0) + (superclass ? 2 : 0)};
  std::vector<Word> payload{0,(Word)witnesses,(Word)metadata->getKind(),
                            (Word)value->Flags.getIntValue() | ((Word)count << 32)};
  if (superclass) { key.push_back((Word)superclass); payload.push_back((Word)superclass); }
  for (unsigned i = 0; i < count; i++) { key.push_back(protocols[i]); payload.push_back(protocols[i]); }
  std::printf(",\"key\":"); words(key.data(),key.size());
  std::printf(",\"full_metadata\":"); words(payload.data(),payload.size());
  if (witnessWords) { std::printf(",\"value_witnesses\":"); words(witnesses,witnessWords); }
  std::puts("}");
  return 1;
}

// Function types (upstream Metadata.cpp, FunctionCacheEntry): kind, flags,
// result, parameters, then the optional parameter flags, differentiability
// kind, global actor, extended flags and thrown error. Eight entries insert
// into one map; the extended entry takes every field, so it is the identity
// check. A typed-throws type is refused: its entry normalizes some thrown types
// and the redirect serves only types without one. The record key is built on
// the host from the words exported here (KINDS.md).
extern "C" int swift_graph_capture_function(
    const void *pointer, unsigned depth, int (*capture)(const Word *, unsigned), int (*cached)(Word)) {
  auto metadata = (const swift::Metadata *)pointer;
  if (!swift::FunctionTypeMetadata::classof(metadata)) return -1;
  auto value = const_cast<swift::FunctionTypeMetadata *>((const swift::FunctionTypeMetadata *)metadata);
  using Constructor = const swift::Metadata *(Word, Word, const void *const *, const uint32_t *, const void *,
                                              const void *, uint32_t, const void *);
  auto constructor = (Constructor *)dlsym(RTLD_DEFAULT, "swift_getExtendedFunctionTypeMetadata");
  auto witnesses = metadata->getValueWitnesses();
  unsigned count = value->getNumParameters();
  auto params = (const void *const *)value->getParameters();
  auto pflags = value->hasParameterFlags() ? (const uint32_t *)value->getParameterFlags() : nullptr;
  Word diff = value->isDifferentiable() ? (Word)value->getDifferentiabilityKind().Value : 0;
  auto actor = (const void *)value->getGlobalActor();
  uint32_t ext = value->getExtendedFlags().getIntValue();
  const char *error = nullptr;
  if (!constructor || !cached((Word)constructor)) error = "function type constructor is not image-backed";
  else if (value->hasThrownError() && value->getThrownError()) error = "typed-throws function type";
  else if (!cached((Word)witnesses)) error = "function type value witnesses are not image-backed";
  else if (2 + count * (pflags ? 2 : 1) + 3 > 63) error = "function type key exceeds the pointer-table limit";
  else if (constructor(value->Flags.getIntValue(), diff, params, pflags, value->ResultType, actor, ext, nullptr) != metadata)
    error = "noncanonical function type metadata";
  // Result, parameters and global actor are metadata edges: image-backed or captured themselves.
  std::vector<const void *> edges{(const void *)value->ResultType};
  for (unsigned i = 0; i < count; i++) edges.push_back(params[i]);
  if (actor) edges.push_back(actor);
  for (auto edge : edges) if (!error && edge && !cached((Word)edge) && !capture((const Word *)edge, depth+1)) {
    std::printf("{\"node\":%llu,\"status\":\"unsupported\",\"reason\":\"unsupported function type dependency\",\"dependency\":%llu}\n",
                (unsigned long long)pointer, (unsigned long long)edge);
    return 0;
  }
  struct Name { const char *data; size_t length; };
  using GetName = Name __attribute__((swiftcall)) (const void *);
  auto getName = (GetName *)dlsym(RTLD_DEFAULT, "swift_getMangledTypeName");
  Name name = error || !getName ? Name{nullptr,0} : getName(metadata);
  if (!error && (!name.data || !name.length)) error = "function type name unavailable";
  Dl_info image = {};
  if (!error && (!dladdr((const void *)constructor, &image) || !image.dli_fname)) error = "function type constructor owner unavailable";
  if (error) {
    std::printf("{\"node\":%llu,\"status\":\"unsupported\",\"reason\":\"%s\",\"metadata_kind\":%u}\n",
                (unsigned long long)pointer,error,unsigned(metadata->getKind()));
    return 0;
  }
  // The whole extent: the end of the last trailing object present, rounded to a word.
  auto end = (const char *)(params + count);
  if (pflags) end = std::max(end, (const char *)(pflags + count));
  if (value->isDifferentiable()) end = std::max(end, (const char *)(value->getDifferentiabilityKindAddress() + 1));
  if (value->hasGlobalActor()) end = std::max(end, (const char *)(value->getGlobalActorAddr() + 1));
  if (value->hasExtendedFlags()) end = std::max(end, (const char *)(value->getExtendedFlagsAddr() + 1));
  size_t size = ((size_t)(end - (const char *)metadata) + 7) / 8;
  std::vector<Word> payload{0, (Word)witnesses};
  for (size_t i = 0; i < size; i++) {
    Word word = 0;
    std::memcpy(&word, (const char *)metadata + 8 * i, std::min<size_t>(8, (size_t)(end - (const char *)metadata) - 8 * i));
    payload.push_back(word);
  }
  std::printf("{\"node\":%llu,\"status\":\"captured\",\"abi_family\":\"function\",\"canonical\":true,\"metadata_kind\":%u,\"name\":",
              (unsigned long long)pointer,unsigned(metadata->getKind()));
  std::putchar('"');
  for (size_t i=0;i<name.length;i++) {
    auto c=(unsigned char)name.data[i];
    if (c=='"' || c=='\\') std::printf("\\%c",c);
    else if (c<32) std::printf("\\u%04x",c);
    else std::putchar(c);
  }
  Word anchor = (Word)dlsym(RTLD_DEFAULT, "swift_getFunctionTypeMetadata");
  std::printf("\",\"owner\":\"%s\",\"key\":[%llu]", image.dli_fname, (unsigned long long)anchor);
  std::printf(",\"full_metadata\":"); words(payload.data(),payload.size());
  std::puts("}");
  return 1;
}

// Tuples (upstream Metadata.cpp, TupleCacheEntry). 26B131 finds a tuple's cache
// entry from its metadata (swift_checkMetadataState and blockOnMetadataDependency
// subtract 112, KINDS.md), so a prebuilt tuple is the whole complete entry: the
// state word, one word before the value witnesses, the embedded value-witness
// table, the header word that points at it, then kind, element count, labels and
// (type, offset) per element. The record keeps that entry; the host checks the
// entry size against the binary. Labels are compared as strings by the runtime
// (and name resolution makes them on the heap), so their text is exported: the
// record carries its own copy and the key a length and hash of it.
static const unsigned TupleEntryPrefix = 112, TupleWitnessOffset = 16;
extern "C" int swift_graph_capture_tuple(
    const void *pointer, unsigned depth, int (*capture)(const Word *, unsigned), int (*cached)(Word)) {
  auto metadata = (const swift::Metadata *)pointer;
  if (!swift::TupleTypeMetadata::classof(metadata)) return -1;
  auto value = (const swift::TupleTypeMetadata *)metadata;
  struct Response { const void *value; Word state; };
  using Constructor = Response __attribute__((swiftcall)) (Word, Word, const void *const *, const char *, const void *);
  auto constructor = (Constructor *)dlsym(RTLD_DEFAULT, "swift_getTupleTypeMetadata");
  using CheckState = Response __attribute__((swiftcall)) (Word, const void *);
  auto checkState = (CheckState *)dlsym(RTLD_DEFAULT, "swift_checkMetadataState");
  auto entry = (const Word *)((const char *)pointer - TupleEntryPrefix);
  auto count = (unsigned)value->NumElements;
  const char *labels = value->Labels;
  std::vector<const void *> types;
  for (unsigned i = 0; i < count; i++) types.push_back(value->getElement(i).Type);
  const char *error = nullptr;
  if (!count) return -1;   // The empty tuple is static.
  if (!constructor || !checkState || !cached((Word)constructor)) error = "tuple constructor is not image-backed";
  else if (count + 3 > 63) error = "tuple key exceeds the pointer-table limit";
  else if ((Word)metadata->getValueWitnesses() != (Word)(entry + TupleWitnessOffset / 8))
    error = "tuple value witnesses are not in the cache entry";
  else if ((entry[0] & 7) != 4 || (entry[0] >> 3)) error = "tuple cache entry is not complete";
  else {
    auto witnesses = entry + TupleWitnessOffset / 8;
    for (unsigned i = 0; !error && i < 8; i++) if (!cached(witnesses[i])) error = "tuple value witness is not image-backed";
  }
  if (!error) {
    Response again = constructor(0, count, types.data(), labels, nullptr), state = checkState(0, pointer);
    if (again.value != pointer || again.state || state.value != pointer || state.state)
      error = "noncanonical or incomplete tuple metadata";
  }
  for (auto type : types) if (!error && !cached((Word)type) && !capture((const Word *)type, depth+1)) {
    std::printf("{\"node\":%llu,\"status\":\"unsupported\",\"reason\":\"unsupported tuple element dependency\",\"dependency\":%llu}\n",
                (unsigned long long)pointer, (unsigned long long)type);
    return 0;
  }
  struct Name { const char *data; size_t length; };
  using GetName = Name __attribute__((swiftcall)) (const void *);
  auto getName = (GetName *)dlsym(RTLD_DEFAULT, "swift_getMangledTypeName");
  Name name = error || !getName ? Name{nullptr,0} : getName(metadata);
  if (!error && (!name.data || !name.length)) error = "tuple name unavailable";
  Dl_info image = {};
  if (!error && (!dladdr((const void *)constructor, &image) || !image.dli_fname)) error = "tuple constructor owner unavailable";
  if (error) {
    std::printf("{\"node\":%llu,\"status\":\"unsupported\",\"reason\":\"%s\",\"metadata_kind\":%u}\n",
                (unsigned long long)pointer,error,unsigned(metadata->getKind()));
    return 0;
  }
  auto string = [](const char *bytes, size_t size) {
    std::putchar('"');
    for (size_t i=0;i<size;i++) {
      auto c=(unsigned char)bytes[i];
      if (c=='"' || c=='\\') std::printf("\\%c",c);
      else if (c<32 || c>126) std::printf("\\u%04x",c);
      else std::putchar(c);
    }
    std::putchar('"');
  };
  std::printf("{\"node\":%llu,\"status\":\"captured\",\"abi_family\":\"tuple\",\"canonical\":true,\"metadata_kind\":%u,\"name\":",
              (unsigned long long)pointer,unsigned(metadata->getKind()));
  string(name.data,name.length);
  std::printf(",\"owner\":"); string(image.dli_fname,std::strlen(image.dli_fname));
  std::printf(",\"labels\":");
  if (labels) string(labels,std::strlen(labels)); else std::printf("null");
  std::printf(",\"key\":[%llu],\"entry_prefix\":%u,\"full_metadata\":", (unsigned long long)constructor, TupleEntryPrefix);
  words(entry, TupleEntryPrefix / 8 + 3 + 2 * count);
  std::puts("}");
  return 1;
}
