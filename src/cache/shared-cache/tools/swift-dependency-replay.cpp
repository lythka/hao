// Replay generated keys through either isolated maps or the installed cache.
// The installed build never maps replacement records or installs interceptors.
#ifdef SWIFT_DEPENDENCY_INSTALLED
#include "frida-gum.h"
#else
#include "witness-runtime.h"
#include "inline-hook.h"
#endif
#include "swift/ABI/Metadata.h"
#ifdef SWIFT_WITNESS_RUNTIME
extern "C" {
#include "swift-witness-runtime.h"
}
static uintptr_t witness_offsets[3];
#define WITNESS_ONCE_OFFSET witness_offsets[0]
#define WITNESS_INITIALIZE_OFFSET witness_offsets[1]
#define WITNESS_MODE_OFFSET witness_offsets[2]
#endif
#include <atomic>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <dlfcn.h>
#include <execinfo.h>
#include <fstream>
#include <map>
#include <signal.h>
#include <set>
#include <string>
#include <sys/mman.h>
#include <unistd.h>
#include <uuid/uuid.h>
#include <vector>
using Word = uintptr_t;
struct Response { const void *value; Word state; };
typedef Response __attribute__((swiftcall)) Generic(Word, const void *const *, const swift::TypeContextDescriptor *);
typedef const void *LookupMetadata(const swift::TypeContextDescriptor *,const void *const *);
typedef const Word *Witness(const void *, const void *, const void *const *);
typedef const Word *__attribute__((swiftcall)) Conforms(const void *, const void *);
struct Name { const char *data; size_t length; };
typedef Name __attribute__((swiftcall)) GetName(const void *);
typedef const void *__attribute__((swiftcall)) Resolve(const char *,size_t,const void *,const void *const *);
typedef const swift::TypeContextDescriptor *__attribute__((swiftcall)) GetContext(const void *);
typedef Response __attribute__((swiftcall)) Access(Word);
typedef Response __attribute__((swiftcall)) CheckState(Word,const void *);
typedef Response __attribute__((swiftcall)) AssociatedType(Word,const Word *,const void *,
    const swift::ProtocolRequirement *,const swift::ProtocolRequirement *);
using ConformingType = const void *(const void *,const swift::ProtocolConformanceDescriptor *);
static ConformingType *conformingType;
typedef int32_t GenericOffset(const swift::TypeContextDescriptor *);
struct SymbolAddress { gpointer address; unsigned count; };
struct Row { Word kind, value; std::vector<Word> key; };
#ifndef SWIFT_DEPENDENCY_INSTALLED
static std::map<std::vector<Word>, Word> metadata, witnesses;
static LookupMetadata *originalMetadata;
static Witness *originalWitness;
using Metatype = const void *(const void *);
static Metatype *originalMetatype;
static Metatype *originalObjCWrapper;
using Existential = const void *(bool, const void *, size_t, const void *const *);
static Existential *originalExistential;
// Function types (record kind 5): the eight entries, each hooked; all key on the first.
static void *originalFunction[8];
#endif
static const char *functionSymbols[8]={"swift_getFunctionTypeMetadata","swift_getFunctionTypeMetadata0",
  "swift_getFunctionTypeMetadata1","swift_getFunctionTypeMetadata2","swift_getFunctionTypeMetadata3",
  "swift_getFunctionTypeMetadataDifferentiable","swift_getFunctionTypeMetadataGlobalActor",
  "swift_getExtendedFunctionTypeMetadata"};
static void *functionEntry[8];
static Word cacheBase;
using ExtendedFunction = const void *(Word, Word, const void *const *, const uint32_t *, const void *, const void *,
                                      uint32_t, const void *);
static ExtendedFunction *extendedFunction;
// Tuples (record kind 6): swiftcall constructor returning a metadata response.
using TupleConstructor = Response __attribute__((swiftcall)) (Word, Word, const void *const *, const char *, const void *);
static TupleConstructor *tuple;
#ifndef SWIFT_DEPENDENCY_INSTALLED
static TupleConstructor *originalTuple;
#endif
static bool tupleKey(Word count, const void *const *elements, const char *labels, std::vector<Word> &key) {
  if (!count || count>60) return false;
  key={(Word)tuple};
  for (Word i=0;i<count;i++) key.push_back((Word)elements[i]);
  uint32_t hash=0x811c9dc5u; size_t length=0;
  if (labels) for (;labels[length];length++) hash=(hash^(unsigned char)labels[length])*0x01000193u;
  key.push_back(cacheBase+length); key.push_back(cacheBase+hash);
  return true;
}
static bool sameLabels(const char *a, const char *b) { return !strcmp(a?a:"",b?b:""); }
// The table key the host built (swift_kinds.function_type): scalars as base + value.
static bool functionKey(Word flags, Word diff, const void *const *params, const uint32_t *pflags,
                        const void *result, const void *actor, uint32_t ext, std::vector<Word> &key) {
  unsigned count=flags&0xffff;
  if ((flags>>32) || (count && !params) || ((flags&0x02000000) && count && !pflags)) return false;
  key={(Word)functionEntry[0],cacheBase+flags,(Word)result};
  for (unsigned i=0;i<count;i++) key.push_back((Word)params[i]);
  if (flags&0x02000000) for (unsigned i=0;i<count;i++) key.push_back(cacheBase+pflags[i]);
  if (flags&0x08000000) key.push_back(cacheBase+diff);
  if (flags&0x10000000) key.push_back((Word)actor);
  if (flags&0x80000000) key.push_back(cacheBase+ext);
  return key.size()<=64;
}
// The record's own fields, read back from its metadata (upstream TrailingObjects order).
static bool functionFields(const Word *m, Word &flags, Word &diff, const void *const *&params, const uint32_t *&pflags,
                           const void *&result, const void *&actor, uint32_t &ext) {
  if (m[0]!=0x302) return false;
  flags=m[1]; unsigned count=flags&0xffff;
  result=(const void *)m[2]; params=(const void *const *)(m+3);
  auto p=(const char *)(m+3+count);
  pflags=nullptr; diff=0; actor=nullptr; ext=0;
  if (flags&0x02000000) { pflags=(const uint32_t *)p; p+=4*count; }
  p=(const char *)(((Word)p+7)&~(Word)7);
  if (flags&0x08000000) { diff=*(const Word *)p; p+=8; }
  if (flags&0x10000000) { actor=*(const void *const *)p; p+=8; }
  if (flags&0x80000000) ext=*(const uint32_t *)p;
  return !(ext&1);
}
static std::atomic<unsigned> metadataHits, witnessHits, metadataMisses, witnessMisses;
static Generic *generic;
static const void *(*metatype)(const void *);
// Objective-C class wrappers (record kind 3): constructor and its inverse.
static const void *(*objcWrapper)(const void *);
static const void *(*objcClass)(const void *);
// Existentials (record kind 4): constructor; its key is entry + bits, superclass, protocols.
static const void *(*existential)(bool, const void *, size_t, const void *const *);
static bool existentialArguments(const std::vector<Word> &key, bool &any, const void *&superclass,
                                 std::vector<const void *> &protocols) {
  Word bits=key[0]-(Word)existential;
  if (bits>3) return false;
  any=bits&1; size_t first=1+((bits>>1)&1);
  if (key.size()<first) return false;
  superclass=(bits&2) ? (const void *)key[1] : nullptr;
  protocols.assign((const void *const *)key.data()+first,(const void *const *)key.data()+key.size());
  return true;
}
static GetContext *getContext;
static CheckState *checkState;
// REPLAY_CONTINUE=1 (diagnostic): log a record whose initialization changes identity and go on, so one run lists them
// all. Never set by metadata-expand; the verdict still fails on any such record.
static bool keepGoing;
static GenericOffset *genericOffset;
static unsigned genericOffsetSymbols;
static std::set<Word> initialized,initializing;
static bool initialize(const void *type) {
  Word identity=(Word)type;
  if (initialized.count(identity)) return true;
  if (!initializing.insert(identity).second) return false;
  auto descriptor=getContext(type);
  auto metadata=(const swift::Metadata *)type;
  bool canonicalStatic=false;
  if (descriptor && swift::StructMetadata::classof(metadata))
    canonicalStatic=((const swift::StructMetadata *)metadata)->isCanonicalStaticallySpecializedGenericMetadata();
  else if (descriptor && swift::EnumMetadata::classof(metadata))
    canonicalStatic=((const swift::EnumMetadata *)metadata)->isCanonicalStaticallySpecializedGenericMetadata();
  else if (descriptor && swift::ClassMetadata::classof(metadata))
    canonicalStatic=((const swift::ClassMetadata *)metadata)->isCanonicalStaticallySpecializedGenericMetadata();
  if (canonicalStatic) { initializing.erase(identity); initialized.insert(identity); return true; }
  Response response={type,0};
  if (swift::MetatypeMetadata::classof(metadata)) {
    auto instance=((const swift::MetatypeMetadata *)metadata)->InstanceType;
    if (!initialize(instance)) return false;
    response.value=metatype(instance);
  } else if (swift::TupleTypeMetadata::classof(metadata) && ((const Word *)type)[1]) {
    auto value=(const swift::TupleTypeMetadata *)metadata;
    std::vector<const void *> elements;
    for (Word i=0;i<value->NumElements;i++) {
      elements.push_back(value->getElement(i).Type);
      if (!initialize(elements.back())) return false;
    }
    auto made=tuple(0,elements.size(),elements.data(),value->Labels,nullptr);
    response.value=made.value; response.state=made.state;
  } else if (swift::FunctionTypeMetadata::classof(metadata)) {
    Word flags,diff; const void *const *params; const uint32_t *pflags; const void *result,*actor; uint32_t ext;
    if (!functionFields((const Word *)type,flags,diff,params,pflags,result,actor,ext)) return false;
    if (!initialize(result) || (actor && !initialize(actor))) return false;
    for (unsigned i=0;i<(flags&0xffff);i++) if (!initialize(params[i])) return false;
    response.value=extendedFunction(flags,diff,params,pflags,result,actor,ext,nullptr);
  } else if (swift::ExistentialTypeMetadata::classof(metadata)) {
    auto value=(const swift::ExistentialTypeMetadata *)metadata;
    auto superclass=value->Flags.hasSuperclassConstraint() ? (const void *)value->getSuperclassConstraint() : nullptr;
    if (superclass && !initialize(superclass)) return false;
    response.value=existential(value->Flags.getClassConstraint()==swift::ProtocolClassConstraint::Any,superclass,
                               value->NumProtocols,(const void *const *)value->getProtocols().data());
  } else if (swift::ObjCClassWrapperMetadata::classof(metadata)) {
    // The class is image-backed; the constructor must return this exact wrapper.
    response.value=objcWrapper(((const swift::ObjCClassWrapperMetadata *)metadata)->Class);
  } else if (descriptor && descriptor->isGeneric()) {
    auto arguments=(const void *const *)type+genericOffset(descriptor);
    unsigned index=0;
    for (auto &parameter:descriptor->getGenericParams())
      if (parameter.hasKeyArgument() && !initialize(arguments[index++])) return false;
    response=generic(0,arguments,descriptor);
  } else if (descriptor && descriptor->AccessFunctionPtr &&
      (descriptor->hasSingletonMetadataInitialization() ||
       descriptor->hasForeignMetadataInitialization())) {
    // Exact-key replay bypasses name resolution, which normally initializes
    // lazy singleton dependencies before they reach a generic constructor.
    auto accessor=(Access *)(void *)descriptor->AccessFunctionPtr.get();
    response=accessor(0);
  }
  bool foreignAlias=false;
  if (descriptor && descriptor->hasForeignMetadataInitialization() &&
      response.value!=type && !response.state) {
    // ForeignMetadataCache uniques duplicate image templates by type context.
    // Both the accessor and the state lookup must identify the same complete
    // canonical object. Catalog record identities are still checked below.
    auto state=checkState(0,type);
    foreignAlias=state.value==response.value && !state.state;
  }
  if ((response.value!=type && !foreignAlias) || response.state) {
    fprintf(stderr,"metadata initialization changed identity %p -> %p (state %zu)\n",type,response.value,response.state);
    return false;
  }
  initializing.erase(identity); initialized.insert(identity); return true;
}
#ifndef SWIFT_DEPENDENCY_INSTALLED
static const void *replaceMetadata(
    const swift::TypeContextDescriptor *descriptor,const void *const *arguments) {
  std::vector<Word> key{(Word)descriptor};
  if (descriptor->isGeneric()) {
    auto count = descriptor->getGenericContextHeader().NumKeyArguments;
    for (unsigned i=0; i<count; i++) key.push_back((Word)arguments[i]);
  }
  auto found=metadata.find(key);
  if (found!=metadata.end()) { metadataHits++; return (void *)found->second; }
  metadataMisses++;
  return originalMetadata(descriptor,arguments);
}
static const void *replaceMetatype(const void *instance) {
#ifdef SWIFT_WITNESS_RUNTIME
  return hao_metatype_lookup(instance);
#else
  auto found=metadata.find({(Word)metatype,(Word)instance});
  if (found!=metadata.end()) { metadataHits++; return (void *)found->second; }
  metadataMisses++;
  return originalMetatype(instance);
#endif
}
static const void *replaceObjCWrapper(const void *cls) {
#ifdef SWIFT_WITNESS_RUNTIME
  return hao_objc_wrapper_lookup(cls);
#else
  auto found=metadata.find({(Word)objcWrapper,(Word)cls});
  if (found!=metadata.end()) { metadataHits++; return (void *)found->second; }
  metadataMisses++;
  return originalObjCWrapper(cls);
#endif
}
static const void *replaceExistential(bool any, const void *superclass, size_t count, const void *const *protocols) {
#ifdef SWIFT_WITNESS_RUNTIME
  return hao_existential_lookup(any,superclass,count,protocols);
#else
  std::vector<Word> key{(Word)existential+(any?1:0)+(superclass?2:0)};
  if (superclass) key.push_back((Word)superclass);
  for (size_t i=0;i<count;i++) key.push_back((Word)protocols[i]);
  auto found=metadata.find(key);
  if (found!=metadata.end()) { metadataHits++; return (void *)found->second; }
  metadataMisses++;
  return originalExistential(any,superclass,count,protocols);
#endif
}
#ifndef SWIFT_WITNESS_RUNTIME
static const void *functionFind(Word flags, Word diff, const void *const *params, const uint32_t *pflags,
                                const void *result, const void *actor, uint32_t ext) {
  std::vector<Word> key;
  if (!functionKey(flags,diff,params,pflags,result,actor,ext,key)) return nullptr;
  auto found=metadata.find(key);
  if (found==metadata.end()) { metadataMisses++; return nullptr; }
  metadataHits++; return (const void *)found->second;
}
#endif
static const void *replaceFunction(Word flags, const void *const *params, const uint32_t *pflags, const void *result) {
#ifdef SWIFT_WITNESS_RUNTIME
  return hao_function_lookup(flags,params,pflags,result);
#else
  auto found=functionFind(flags,0,params,pflags,result,nullptr,0);
  return found ? found : ((const void *(*)(Word,const void *const *,const uint32_t *,const void *))originalFunction[0])(
      flags,params,pflags,result);
#endif
}
static const void *replaceFunction0(Word flags, const void *result) {
#ifdef SWIFT_WITNESS_RUNTIME
  return hao_function0_lookup(flags,result);
#else
  auto found=(flags&0x02000000) ? nullptr : functionFind(flags,0,nullptr,nullptr,result,nullptr,0);
  return found ? found : ((const void *(*)(Word,const void *))originalFunction[1])(flags,result);
#endif
}
static const void *replaceFunction1(Word flags, const void *a0, const void *result) {
#ifdef SWIFT_WITNESS_RUNTIME
  return hao_function1_lookup(flags,a0,result);
#else
  const void *params[]={a0};
  auto found=(flags&0x02000000) ? nullptr : functionFind(flags,0,params,nullptr,result,nullptr,0);
  return found ? found : ((const void *(*)(Word,const void *,const void *))originalFunction[2])(flags,a0,result);
#endif
}
static const void *replaceFunction2(Word flags, const void *a0, const void *a1, const void *result) {
#ifdef SWIFT_WITNESS_RUNTIME
  return hao_function2_lookup(flags,a0,a1,result);
#else
  const void *params[]={a0,a1};
  auto found=(flags&0x02000000) ? nullptr : functionFind(flags,0,params,nullptr,result,nullptr,0);
  return found ? found : ((const void *(*)(Word,const void *,const void *,const void *))originalFunction[3])(
      flags,a0,a1,result);
#endif
}
static const void *replaceFunction3(Word flags, const void *a0, const void *a1, const void *a2, const void *result) {
#ifdef SWIFT_WITNESS_RUNTIME
  return hao_function3_lookup(flags,a0,a1,a2,result);
#else
  const void *params[]={a0,a1,a2};
  auto found=(flags&0x02000000) ? nullptr : functionFind(flags,0,params,nullptr,result,nullptr,0);
  return found ? found : ((const void *(*)(Word,const void *,const void *,const void *,const void *))
                          originalFunction[4])(flags,a0,a1,a2,result);
#endif
}
static const void *replaceFunctionDifferentiable(Word flags, Word diff, const void *const *params,
                                                 const uint32_t *pflags, const void *result) {
#ifdef SWIFT_WITNESS_RUNTIME
  return hao_function_differentiable_lookup(flags,diff,params,pflags,result);
#else
  auto found=functionFind(flags,diff,params,pflags,result,nullptr,0);
  return found ? found : ((const void *(*)(Word,Word,const void *const *,const uint32_t *,const void *))
                          originalFunction[5])(flags,diff,params,pflags,result);
#endif
}
static const void *replaceFunctionGlobalActor(Word flags, Word diff, const void *const *params,
                                              const uint32_t *pflags, const void *result, const void *actor) {
#ifdef SWIFT_WITNESS_RUNTIME
  return hao_function_global_actor_lookup(flags,diff,params,pflags,result,actor);
#else
  auto found=functionFind(flags,diff,params,pflags,result,actor,0);
  return found ? found : ((const void *(*)(Word,Word,const void *const *,const uint32_t *,const void *,const void *))
                          originalFunction[6])(flags,diff,params,pflags,result,actor);
#endif
}
static const void *replaceFunctionExtended(Word flags, Word diff, const void *const *params, const uint32_t *pflags,
                                           const void *result, const void *actor, uint32_t ext, const void *thrown) {
#ifdef SWIFT_WITNESS_RUNTIME
  return hao_function_extended_lookup(flags,diff,params,pflags,result,actor,ext,thrown);
#else
  // Isolated replay records have no thrown error; the runtime's own normalization stays in the original.
  auto found=thrown ? nullptr : functionFind(flags,diff,params,pflags,result,actor,ext);
  return found ? found : ((ExtendedFunction *)originalFunction[7])(flags,diff,params,pflags,result,actor,ext,thrown);
#endif
}
static void *functionReplacements[8]={(void *)replaceFunction,(void *)replaceFunction0,(void *)replaceFunction1,
  (void *)replaceFunction2,(void *)replaceFunction3,(void *)replaceFunctionDifferentiable,
  (void *)replaceFunctionGlobalActor,(void *)replaceFunctionExtended};
static Response __attribute__((swiftcall)) replaceTuple(Word request, Word flags, const void *const *elements,
                                                         const char *labels, const void *proposed) {
#ifdef SWIFT_WITNESS_RUNTIME
  auto found=hao_tuple_lookup(request,flags,elements,labels,proposed);
  return {found.value,found.state};
#else
  std::vector<Word> key;   // TupleTypeFlags: count in the low 16 bits, NonConstantLabels above
  if (tupleKey(flags&0xffff,elements,labels,key)) {
    auto found=metadata.find(key);
    if (found!=metadata.end() && sameLabels(((const char *const *)found->second)[2],labels)) {
      metadataHits++; return {(const void *)found->second,0};
    }
  }
  metadataMisses++;
  return originalTuple(request,flags,elements,labels,proposed);
#endif
}
static const Word *replaceWitness(const void *descriptor, const void *type, const void *const *arguments) {
#ifdef SWIFT_WITNESS_RUNTIME
  return (const Word *)hao_witness_lookup(descriptor,type,arguments);
#else
  auto found=witnesses.find({(Word)descriptor,(Word)type});
  if (found!=witnesses.end()) { witnessHits++; return (const Word *)found->second; }
  witnessMisses++;
  return originalWitness(descriptor,type,arguments);
#endif
}
#ifdef SWIFT_WITNESS_RUNTIME
static const void *runtimeLookup(const void *table,const void *key,size_t count,const void **rest) {
  if (count!=1) return nullptr;
  auto &entries=table==&metadata ? metadata : witnesses;
  auto found=entries.find({(Word)key,(Word)rest[0]});
  if (found!=entries.end()) { (table==&metadata ? metadataHits : witnessHits)++; return (const void *)found->second; }
  return nullptr;
}
static const void *runtimeMetatypeFallback(const void *instance) {
  metadataMisses++; return originalMetatype(instance);
}
static const void *runtimeObjCWrapperFallback(const void *cls) {
  metadataMisses++; return originalObjCWrapper(cls);
}
static const void *runtimeExistentialFallback(bool any, const void *superclass, size_t count, const void *const *protocols) {
  metadataMisses++; return originalExistential(any,superclass,count,protocols);
}
static Response __attribute__((swiftcall)) runtimeTupleFallback(Word request, Word flags, const void *const *elements,
                                                                 const char *labels, const void *proposed) {
  metadataMisses++; return originalTuple(request,flags,elements,labels,proposed);
}
static const void *runtimeLookupWide(const void *table,const void *key,size_t count,const void **rest) {
  std::vector<Word> words{(Word)key};
  for (size_t i=0;i<count;i++) words.push_back((Word)rest[i]);
  auto found=metadata.find(words);
  (void)table;
  if (found!=metadata.end()) { metadataHits++; return (const void *)found->second; }
  return nullptr;
}
static const void *runtimeFallback(const void *descriptor,const void *type,const void *const *arguments) {
  witnessMisses++; return originalWitness(descriptor,type,arguments);
}
#endif
#endif
static gboolean metadataSymbol(const GumSymbolDetails *symbol, gpointer opaque) {
  auto result=static_cast<SymbolAddress *>(opaque);
  if (!strcmp(symbol->name,"_ZN5swift24findConformingSuperclassEPKNS_14TargetMetadataINS_9InProcessEEEPKNS_35TargetProtocolConformanceDescriptorIS1_EE")) conformingType=(ConformingType *)symbol->address;
  // Intercept the precomputed-data lookup, not swift_getGenericMetadata. The
  // latter must still register every returned type in its metadata-state cache.
  const char *name="_ZN5swift28getLibPrespecializedMetadataEPKNS_27TargetTypeContextDescriptorINS_9InProcessEEEPKPKv";
  if (!strcmp(symbol->name,name)) { result->address=(gpointer)symbol->address; result->count++; }
  const char *offset="_ZNK5swift27TargetTypeContextDescriptorINS_9InProcessEE24getGenericArgumentOffsetEv";
  if (!strcmp(symbol->name,offset)) { genericOffset=(GenericOffset *)symbol->address; genericOffsetSymbols++; }
  return TRUE;
}
static void readBytes(FILE *f, void *dest, size_t size) {
  if (fread(dest,1,size,f)!=size) { fprintf(stderr,"truncated dependency replay input\n"); exit(3); }
}
static Word readWord(FILE *f) { Word value; readBytes(f,&value,sizeof(value)); return value; }
static void fault(int signal) {
  void *frames[64]; int count=backtrace(frames,64);
  backtrace_symbols_fd(frames,count,STDERR_FILENO);
  _exit(128+signal);
}
int main(int argc,char **argv) {
  if (argc!=3) return 2;
#ifdef SWIFT_WITNESS_RUNTIME
  std::string profilePath(argv[1]);
  auto slash=profilePath.find_last_of('/');
  profilePath=(slash==std::string::npos?std::string():profilePath.substr(0,slash+1))+"runtime-profile.bin";
  FILE *profile=fopen(profilePath.c_str(),"rb");
  if (!profile || fread(witness_offsets,1,sizeof(witness_offsets),profile)!=sizeof(witness_offsets) || fgetc(profile)!=EOF) return 3;
  fclose(profile);
#endif
  keepGoing=getenv("REPLAY_CONTINUE")!=nullptr;
  alarm(keepGoing?900:90);
  setbuf(stdout,nullptr);
  // Preserve the failing native call path even when this dev image does not
  // save a crash report for a short-lived root helper.
  struct sigaction action={}; action.sa_handler=fault; action.sa_flags=SA_RESETHAND;
  for (int signal:{SIGSEGV,SIGBUS,SIGABRT}) sigaction(signal,&action,nullptr);
  auto cacheRange=(const void *(*)(size_t *))dlsym(RTLD_DEFAULT,"_dyld_get_shared_cache_range");
  auto cacheUUID=(bool (*)(uuid_t))dlsym(RTLD_DEFAULT,"_dyld_get_shared_cache_uuid");
  uuid_t uuid,expected;
  size_t cacheSize=0;
  if (!cacheRange || !cacheUUID || !cacheUUID(uuid)) return 4;
  Word base=(Word)cacheRange(&cacheSize);
  FILE *file=fopen(argv[1],"rb"); if (!file) return 5;
  char magic[8]; readBytes(file,magic,8); readBytes(file,expected,16);
#ifdef SWIFT_DEPENDENCY_INSTALLED
  constexpr bool installed=true;
  const char *expectedMagic="SWINS001";
#else
  constexpr bool installed=false;
  const char *expectedMagic="SWDEP001";
#endif
  if (memcmp(magic,expectedMagic,8) || memcmp(uuid,expected,16)) return 6;
  Word oldBase=readWord(file),oldAddress=readWord(file),size=readWord(file);
  Word pointerCount=readWord(file),recordCount=readWord(file);
#ifdef SWIFT_DEPENDENCY_INSTALLED
  if (size || pointerCount || oldAddress) return 8;
  auto rebase=[&](Word pointer) { return base+pointer-oldBase; };
#else
  auto arena=(unsigned char *)mmap(nullptr,size,PROT_READ|PROT_WRITE,MAP_PRIVATE|MAP_ANON,-1,0);
  if (arena==MAP_FAILED) return 7;
  readBytes(file,arena,size);
  auto rebase=[&](Word pointer) {
    if (pointer>=oldAddress && pointer-oldAddress<size) return (Word)arena+pointer-oldAddress;
    return base+pointer-oldBase;
  };
  for (Word i=0;i<pointerCount;i++) {
    Word field=readWord(file),target=rebase(readWord(file));
    if (field<oldAddress || field-oldAddress>size-8) return 8;
    // Four-byte-aligned layout-program pointer fields are legal on x86_64.
    memcpy(arena+field-oldAddress,&target,8);
  }
#endif
  std::vector<Row> records;
  for (Word i=0;i<recordCount;i++) {
    Row row; row.kind=readWord(file); Word count=readWord(file); row.value=rebase(readWord(file));
    for (Word j=0;j<count;j++) row.key.push_back(rebase(readWord(file)));
#ifndef SWIFT_DEPENDENCY_INSTALLED
    (row.kind==1 ? witnesses : metadata).emplace(row.key,row.value);
#endif
    records.push_back(row);
  }
  fclose(file);
  auto core=dlopen("/usr/lib/swift/libswiftCore.dylib",RTLD_NOW|RTLD_LOCAL);
  generic=(Generic *)dlsym(core,"swift_getGenericMetadata");
  getContext=(GetContext *)dlsym(core,"swift_getTypeContextDescriptor");
  checkState=(CheckState *)dlsym(core,"swift_checkMetadataState");
  metatype=(decltype(metatype))dlsym(core,"swift_getMetatypeMetadata");
  objcWrapper=(decltype(objcWrapper))dlsym(core,"swift_getObjCClassMetadata");
  objcClass=(decltype(objcClass))dlsym(core,"swift_getObjCClassFromMetadata");
  existential=(decltype(existential))dlsym(core,"swift_getExistentialTypeMetadata");
  for (unsigned i=0;i<8;i++) functionEntry[i]=dlsym(core,functionSymbols[i]);
  extendedFunction=(ExtendedFunction *)functionEntry[7];
  tuple=(TupleConstructor *)dlsym(core,"swift_getTupleTypeMetadata");
  cacheBase=base;
  auto witness=(Witness *)dlsym(core,"swift_getWitnessTable");
  auto conforms=(Conforms *)dlsym(core,"swift_conformsToProtocol");
  auto name=(GetName *)dlsym(core,"swift_getMangledTypeName");
  auto resolve=(Resolve *)dlsym(core,"swift_getTypeByMangledNameInContext");
  for (auto entry:functionEntry) if (!entry) return 10;
  if (!tuple) return 10;
  if (!resolve || !metatype || !objcWrapper || !objcClass || !existential || !generic || !getContext || !checkState || !witness ||
      !conforms || !name) return 10;
  gum_init_embedded();
#ifndef SWIFT_DEPENDENCY_INSTALLED
  static InlineHook metatypeHook,wrapperHook,existentialHook,witnessHook,metadataHook,functionHooks[8],tupleHook;  // inline-hook.h: no GumInterceptor on 27
  bool internalWitness=false;
  auto witnessImpl=witness_implementation((gpointer)witness,&internalWitness);
#endif
  auto module=gum_process_find_module_by_name("libswiftCore.dylib");
  SymbolAddress metadataImpl={};
  gum_module_enumerate_symbols(module,metadataSymbol,&metadataImpl); g_object_unref(module);
  if (genericOffsetSymbols!=1 || !conformingType) return 11;
#ifndef SWIFT_DEPENDENCY_INSTALLED
  if (!internalWitness || metadataImpl.count!=1) return 11;
#ifdef SWIFT_WITNESS_RUNTIME
  hao_witness_runtime={(const intptr_t *)(base+WITNESS_ONCE_OFFSET),(void (*)(void))(base+WITNESS_INITIALIZE_OFFSET),
      (const uint32_t *)(base+WITNESS_MODE_OFFSET),&witnesses,runtimeLookup,runtimeFallback};
  hao_metatype_runtime={(const intptr_t *)(base+WITNESS_ONCE_OFFSET),(void (*)(void))(base+WITNESS_INITIALIZE_OFFSET),
      (const uint32_t *)(base+WITNESS_MODE_OFFSET),&metadata,runtimeLookup,(void *)metatype,runtimeMetatypeFallback};
  hao_objc_wrapper_runtime={&metadata,runtimeLookup,(void *)objcWrapper,runtimeObjCWrapperFallback};
  hao_existential_runtime={&metadata,runtimeLookupWide,(const char *)(void *)existential,runtimeExistentialFallback};
  {
    struct FunctionRuntime *configs[8]={&hao_function_runtime,&hao_function0_runtime,&hao_function1_runtime,
      &hao_function2_runtime,&hao_function3_runtime,&hao_function_differentiable_runtime,
      &hao_function_global_actor_runtime,&hao_function_extended_runtime};
    // Misses go straight to the original (counted as fallbacks there); originals are set when hooked below.
    for (unsigned i=0;i<8;i++) *configs[i]={&metadata,runtimeLookupWide,(const char *)functionEntry[0],
      (const char *)base,nullptr,dlsym(core,"$ss5NeverOMn"),dlsym(core,"$ss5ErrorMp")};
  }
  hao_tuple_runtime={&metadata,runtimeLookupWide,(const char *)(void *)tuple,(const char *)base,(const void *)runtimeTupleFallback};
#endif
  bool hasMetatypes=false;
  for (auto &row:records) if(row.kind==2) hasMetatypes=true;
  if (hasMetatypes && !inline_replace(metatypeHook,(gpointer)metatype,(gpointer)replaceMetatype,
      (gpointer *)&originalMetatype)) return 16;
  bool hasWrappers=false;
  for (auto &row:records) if(row.kind==3) hasWrappers=true;
  if (hasWrappers && !inline_replace(wrapperHook,(gpointer)objcWrapper,(gpointer)replaceObjCWrapper,
      (gpointer *)&originalObjCWrapper)) return 19;
  bool hasExistentials=false;
  for (auto &row:records) if(row.kind==4) hasExistentials=true;
  if (hasExistentials && !inline_replace(existentialHook,(gpointer)existential,(gpointer)replaceExistential,
      (gpointer *)&originalExistential)) return 20;
  bool hasTuples=false;
  for (auto &row:records) if(row.kind==6) hasTuples=true;
  if (hasTuples && !inline_replace(tupleHook,(gpointer)tuple,(gpointer)replaceTuple,(gpointer *)&originalTuple)) return 22;
  bool hasFunctions=false;
  for (auto &row:records) if(row.kind==5) hasFunctions=true;
  if (hasFunctions) for (unsigned i=0;i<8;i++)
    if (!inline_replace(functionHooks[i],(gpointer)functionEntry[i],(gpointer)functionReplacements[i],
                        (gpointer *)&originalFunction[i])) return 21;
#ifdef SWIFT_WITNESS_RUNTIME
  {
    struct FunctionRuntime *configs[8]={&hao_function_runtime,&hao_function0_runtime,&hao_function1_runtime,
      &hao_function2_runtime,&hao_function3_runtime,&hao_function_differentiable_runtime,
      &hao_function_global_actor_runtime,&hao_function_extended_runtime};
    for (unsigned i=0;i<8;i++) configs[i]->original=originalFunction[i];
  }
#endif
  if (!inline_replace(witnessHook,witnessImpl,(gpointer)replaceWitness,(gpointer *)&originalWitness)) return 12;
  if (!inline_replace(metadataHook,metadataImpl.address,(gpointer)replaceMetadata,
      (gpointer *)&originalMetadata)) return 13;
#endif
  // Framework initializers can request metadata. Register the candidate first
  // so those requests cannot establish competing process-local identities.
  std::ifstream loads(argv[2]); std::string path;
  while (std::getline(loads,path)) if (!path.empty() && !dlopen(path.c_str(),RTLD_LAZY|RTLD_LOCAL)) {
    fprintf(stderr,"load %s: %s\n",path.c_str(),dlerror()); return 9;
  }
  unsigned directMetadata=0,directWitness=0,ordinary=0,adopted=0,named=0,failures=0;
  unsigned ordinaryFallbacks=0,ordinaryVariants=0,ordinaryValidated=0;
  std::map<std::vector<Word>,size_t> expectedWitnesses;
  for (size_t index=0;index<records.size();index++)
    if (records[index].kind==1) expectedWitnesses.emplace(records[index].key,index);
  unsigned metatypes=0,metatypeResolved=0,metatypeValues=0;
  unsigned wrappers=0,wrapperResolved=0,wrapperClasses=0;
  unsigned existentials=0,existentialResolved=0,existentialLayouts=0;
  unsigned functions=0,functionResolved=0,functionEntries=0,functionArgumentAliases=0;
  unsigned tuples=0,tupleResolved=0,tupleStates=0,tupleArgumentAliases=0;
  auto associatedType=(AssociatedType *)dlsym(core,"swift_getAssociatedTypeWitness");
  if (!associatedType) return 18;
  unsigned associatedRequests=0,associatedValidated=0;
  // Exercise associated types before the metadata loop warms every dependency.
  // A captured completion memo can otherwise pass identity replay yet crash a
  // real app's first metadata-state check (PhotosSectionPickerContext? on r14).
  for (size_t i=0;i<records.size();i++) if (records[i].kind==1) {
    auto &row=records[i];
    if (!initialize((void *)row.key[1])) {
      if (!keepGoing) return 15;
      printf("{\"identity_failure\":%zu,\"phase\":\"associated\"}\n",i); continue;
    }
    auto descriptor=(const swift::ProtocolConformanceDescriptor *)row.key[0];
    auto table=(const Word *)row.value;
    std::vector<const void *> arguments;
    for (const auto &requirement:descriptor->getConditionalRequirements())
      if (requirement.Flags.hasKeyArgument()) arguments.push_back((const void *)table[-1-(int)arguments.size()]);
    auto found=witness(descriptor,(const void *)row.key[1],arguments.data());
    if (found!=table) return 18;
    auto requirements=descriptor->getProtocol()->getRequirements();
    auto base=requirements.data()-swift::WitnessTableFirstRequirementOffset;
    for (const auto &requirement:requirements) {
      if (requirement.Flags.getKind()!=swift::ProtocolRequirementFlags::Kind::AssociatedTypeAccessFunction) continue;
      printf("{\"associated_begin\":%zu,\"slot\":%zu}\n",i,(size_t)(&requirement-base));
      auto response=associatedType(0,table,(const void *)row.key[1],base,&requirement);
      associatedRequests++;
      if (!response.value || response.state) return 18;
      auto state=checkState(0,response.value);
      if (state.value!=response.value || state.state) return 18;
      associatedValidated++;
    }
  }
  printf("{\"associated_summary\":true,\"before_metadata_replay\":true,\"requests\":%u,\"validated\":%u}\n",
         associatedRequests,associatedValidated);
  for (size_t i=0;i<records.size();i++) {
    auto &row=records[i]; bool direct=false,canonical=false;
    const char *ordinarySource="invalid";
    size_t ordinaryRecord=records.size();
    bool ordinaryCached=false;
    printf("{\"begin\":%zu,\"kind\":%zu}\n",i,row.kind);
    if (row.kind!=1) {
      if (!initialize((void *)row.value)) {
        if (!keepGoing) return 15;
        printf("{\"identity_failure\":%zu,\"phase\":\"metadata\"}\n{\"record\":%zu,\"direct\":false}\n",i,i);
        failures++; continue;
      }
      if (row.kind==2) {
        if(row.key.size()!=2 || row.key[0]!=(Word)metatype) return 14;
        direct=metatype((const void *)row.key[1])==(const void *)row.value;
      } else if (row.kind==3) {
        if(row.key.size()!=2 || row.key[0]!=(Word)objcWrapper) return 14;
        direct=objcWrapper((const void *)row.key[1])==(const void *)row.value;
      } else if (row.kind==6) {
        auto value=(const swift::TupleTypeMetadata *)row.value;
        std::vector<const void *> elements; std::vector<Word> key;
        for (Word e=0;e<value->NumElements;e++) elements.push_back(value->getElement(e).Type);
        if (!tupleKey(elements.size(),elements.data(),value->Labels,key) || key!=row.key) return 14;
        auto made=tuple(0,elements.size(),elements.data(),value->Labels,nullptr);
        direct=made.value==(const void *)row.value && !made.state;
      } else if (row.kind==5) {
        Word flags,diff; const void *const *params; const uint32_t *pflags; const void *result,*actor; uint32_t ext;
        std::vector<Word> key;
        if (!functionFields((const Word *)row.value,flags,diff,params,pflags,result,actor,ext) ||
            !functionKey(flags,diff,params,pflags,result,actor,ext,key) || key!=row.key) return 14;
        direct=extendedFunction(flags,diff,params,pflags,result,actor,ext,nullptr)==(const void *)row.value;
      } else if (row.kind==4) {
        bool any; const void *superclass; std::vector<const void *> protocols;
        if (!existentialArguments(row.key,any,superclass,protocols)) return 14;
        direct=existential(any,superclass,protocols.size(),protocols.data())==(const void *)row.value;
      } else {
        auto descriptor=(const swift::TypeContextDescriptor *)row.key[0];
        if (!descriptor->isGeneric() || descriptor->getGenericContextHeader().NumKeyArguments+1!=row.key.size()) return 14;
        auto response=generic(0,(const void *const *)(row.key.data()+1),descriptor);
        direct=response.value==(const void *)row.value && response.state==0;
      }
      directMetadata+=direct;
      auto typeName=name((void *)row.value);
      if (typeName.data && typeName.length) named++; else failures++;
      canonical=true;
      if(row.kind==2) {
        metatypes++;
        bool resolved=typeName.data && resolve(typeName.data,typeName.length,nullptr,nullptr)==(void *)row.value;
        metatypeResolved+=resolved;
        auto type=(const swift::Metadata *)row.value;
        auto values=type->getValueWitnesses();
        Word value=row.key[1],copy=0;
        if(values->getSize()!=sizeof(Word)) return 17;
        values->initializeWithCopy((swift::OpaqueValue *)&copy,(swift::OpaqueValue *)&value,type);
        bool copied=copy==value;
        values->destroy((swift::OpaqueValue *)&copy,type);
        metatypeValues+=copied;
        if(!resolved || !copied) failures++;
      }
      if(row.kind==3) {
        // The demangler reaches the wrapper through objc_getClass and the
        // constructor; the inverse reads the class field back.
        wrappers++;
        bool resolved=typeName.data && resolve(typeName.data,typeName.length,nullptr,nullptr)==(void *)row.value;
        wrapperResolved+=resolved;
        bool classRead=objcClass((const void *)row.value)==(const void *)row.key[1];
        wrapperClasses+=classRead;
        if(!resolved || !classRead) failures++;
      }
      if(row.kind==4) {
        // The demangler builds the composition and calls the constructor; the
        // metadata's own flags, superclass and protocols read back as the key.
        existentials++;
        bool resolved=typeName.data && resolve(typeName.data,typeName.length,nullptr,nullptr)==(void *)row.value;
        existentialResolved+=resolved;
        bool any; const void *superclass; std::vector<const void *> protocols;
        existentialArguments(row.key,any,superclass,protocols);
        auto value=(const swift::ExistentialTypeMetadata *)row.value;
        bool layout=value->getKind()==swift::MetadataKind::Existential &&
          (value->Flags.getClassConstraint()==swift::ProtocolClassConstraint::Any)==any &&
          value->Flags.hasSuperclassConstraint()==(superclass!=nullptr) &&
          (!superclass || (const void *)value->getSuperclassConstraint()==superclass) &&
          value->NumProtocols==protocols.size();
        for (size_t p=0;layout && p<protocols.size();p++)
          layout=*(const Word *)&value->getProtocols()[p]==(Word)protocols[p];
        existentialLayouts+=layout;
        if(!resolved || !layout) failures++;
      }
      if(row.kind==5) {
        // The demangler picks its own entry; then every entry that can express the
        // type (by parameter count, flags and fields) must return the same object.
        functions++;
        auto named=typeName.data ? (const Word *)resolve(typeName.data,typeName.length,nullptr,nullptr) : nullptr;
        bool resolved=named==(const Word *)row.value;
        if (!resolved && named && named[0]==0x302 && named[1]==((const Word *)row.value)[1]) {
          // Name resolution builds each argument itself. An imported (foreign) type has one canonical object per
          // process, chosen among duplicate image templates by load order; when this process chose another one,
          // the name builds a different, equally valid key. Accept only that difference: both native APIs agree
          // that the recorded argument stands for the resolved one (as prepare_argument does).
          Word f2,d2; const void *const *p2; const uint32_t *pf2; const void *r2,*a2; uint32_t e2;
          Word f1,d1; const void *const *p1; const uint32_t *pf1; const void *r1,*a1; uint32_t e1;
          functionFields(named,f2,d2,p2,pf2,r2,a2,e2);
          functionFields((const Word *)row.value,f1,d1,p1,pf1,r1,a1,e1);
          auto sameNominal=[](const void *x,const void *y) {
            return x==y || (x && y && checkState(0,x).value==y);
          };
          bool alias=d1==d2 && e1==e2 && sameNominal(r1,r2) && sameNominal(a1,a2);
          for (unsigned k=0;alias && k<(f1&0xffff);k++) alias=sameNominal(p1[k],p2[k]) && (!pf1 || pf1[k]==pf2[k]);
          if (alias) { functionArgumentAliases++; resolved=true; }
          printf("{\"function_name_differs\":%zu,\"argument_alias\":%s,\"edges\":[[%llu,%llu]",i,alias?"true":"false",
                 (unsigned long long)r1,(unsigned long long)r2);
          for (unsigned k=0;k<(f1&0xffff);k++) printf(",[%llu,%llu]",(unsigned long long)p1[k],(unsigned long long)p2[k]);
          puts("]}");
        }
        functionResolved+=resolved;
        Word flags,diff; const void *const *params; const uint32_t *pflags; const void *result,*actor; uint32_t ext;
        functionFields((const Word *)row.value,flags,diff,params,pflags,result,actor,ext);
        auto value=(const void *)row.value; unsigned count=flags&0xffff; bool plain=!(flags&0x98000000);
        bool same=extendedFunction(flags,diff,params,pflags,result,actor,ext,nullptr)==value;
        if (flags&0x10000000 && !(flags&0x80000000))
          same=same && ((const void *(*)(Word,Word,const void *const *,const uint32_t *,const void *,const void *))
                        functionEntry[6])(flags,diff,params,pflags,result,actor)==value;
        if (flags&0x08000000 && !(flags&0x90000000))
          same=same && ((const void *(*)(Word,Word,const void *const *,const uint32_t *,const void *))
                        functionEntry[5])(flags,diff,params,pflags,result)==value;
        if (plain) {
          same=same && ((const void *(*)(Word,const void *const *,const uint32_t *,const void *))functionEntry[0])(
                           flags,params,pflags,result)==value;
          if (!(flags&0x02000000)) {
            if (count==0) same=same && ((const void *(*)(Word,const void *))functionEntry[1])(flags,result)==value;
            if (count==1) same=same && ((const void *(*)(Word,const void *,const void *))functionEntry[2])(
                                           flags,params[0],result)==value;
            if (count==2) same=same && ((const void *(*)(Word,const void *,const void *,const void *))functionEntry[3])(
                                           flags,params[0],params[1],result)==value;
            if (count==3) same=same && ((const void *(*)(Word,const void *,const void *,const void *,const void *))
                                        functionEntry[4])(flags,params[0],params[1],params[2],result)==value;
          }
        }
        functionEntries+=same;
        if(!resolved || !same) failures++;
      }
      if(row.kind==6) {
        // The entry in front of the metadata must read Complete through the runtime's own state check; the
        // name builds the tuple again (an element may resolve to another template of a foreign type).
        tuples++;
        auto value=(const swift::TupleTypeMetadata *)row.value;
        auto state=checkState(0,value);
        bool complete=state.value==(const void *)value && !state.state;
        tupleStates+=complete;
        auto named=typeName.data ? (const swift::TupleTypeMetadata *)resolve(typeName.data,typeName.length,nullptr,nullptr) : nullptr;
        bool resolved=named==value;
        if (!resolved && named && named->getKind()==swift::MetadataKind::Tuple &&
            named->NumElements==value->NumElements && sameLabels(named->Labels,value->Labels)) {
          bool alias=true;
          for (Word e=0;alias && e<value->NumElements;e++) {
            auto x=value->getElement(e).Type, y=named->getElement(e).Type;
            alias=x==y || checkState(0,x).value==y;
          }
          if (alias) { tupleArgumentAliases++; resolved=true; }
          printf("{\"tuple_name_differs\":%zu,\"argument_alias\":%s}\n",i,alias?"true":"false");
        }
        tupleResolved+=resolved;
        if(!resolved || !complete) failures++;
      }
    } else {
      if (!initialize((void *)row.key[1])) {
        if (!keepGoing) return 15;
        printf("{\"identity_failure\":%zu,\"phase\":\"witness\"}\n{\"record\":%zu,\"direct\":false}\n",i,i);
        failures++; continue;
      }
      auto descriptor=(const swift::ProtocolConformanceDescriptor *)row.key[0];
      auto table=(const Word *)row.value;
      std::vector<const void *> arguments;
      unsigned index=0;
      for (auto &requirement:descriptor->getConditionalRequirements())
        if (requirement.Flags.hasKeyArgument()) arguments.push_back((const void *)table[-1-static_cast<int>(index++)]);
      direct=witness(descriptor,(const void *)row.key[1],arguments.data())==table;
      directWitness+=direct;
      printf("{\"witness_direct\":%zu,\"matched\":%s}\n",i,direct?"true":"false");
      auto found=conforms((const void *)row.key[1],descriptor->getProtocol());
      ordinary++;
      canonical=false;
      if (found && ((const swift::ProtocolConformanceDescriptor *)found[0])->getProtocol()==descriptor->getProtocol()) {
        // Native ordinary lookup may select an imported duplicate or inherited
        // conformance. Check that constructor's exact catalog identity when
        // present; a validated runtime-only result is still a coverage miss.
        auto selectedDescriptor=(const swift::ProtocolConformanceDescriptor *)found[0];
        auto selectedType=conformingType((const void *)row.key[1],selectedDescriptor);
        auto expected=expectedWitnesses.find({(Word)selectedDescriptor,(Word)selectedType});
        if (expected!=expectedWitnesses.end()) {
          ordinarySource="catalog";
          ordinaryRecord=expected->second;
          canonical=(Word)found==records[ordinaryRecord].value;
          ordinaryCached=canonical;
          adopted+=canonical;
          ordinaryVariants+=canonical && records[ordinaryRecord].key!=row.key;
        } else {
          ordinarySource="runtime";
          std::vector<const void *> selectedArguments;
          for (const auto &requirement:selectedDescriptor->getConditionalRequirements())
            if (requirement.Flags.hasKeyArgument()) selectedArguments.push_back((const void *)found[-1-(int)selectedArguments.size()]);
          canonical=witness(selectedDescriptor,selectedType,selectedArguments.data())==found;
          ordinaryFallbacks+=canonical;
        }
      }
      ordinaryValidated+=canonical;
    }
    if (!direct || !canonical) failures++;
    printf("{\"record\":%zu,\"direct\":%s,\"ordinary\":%s",i,direct?"true":"false",row.kind==1?(ordinaryCached?"true":"false"):"null");
    if (row.kind==1) {
      printf(",\"ordinary_valid\":%s,\"ordinary_source\":\"%s\",\"ordinary_record\":",canonical?"true":"false",ordinarySource);
      if (ordinaryRecord<records.size()) printf("%zu",ordinaryRecord); else printf("null");
    }
    puts("}");
  }
  bool policyDisabled=false, runtimePolicy=false;
  int wrapperPolicy=-1,metatypePolicy=-1,existentialPolicy=-1,functionPolicy=-1,tuplePolicy=-1;
#ifdef SWIFT_WITNESS_RUNTIME
  runtimePolicy=true;
  bool witnessPolicyPassed=true,policyTested=false;
  // Only this helper's COW runtime state is changed. A disabled native mode
  // must skip the generated map while preserving constructor arguments.
  for (auto &row:records) if (row.kind==1) {
    auto descriptor=(const swift::ProtocolConformanceDescriptor *)row.key[0];
    auto table=(const Word *)row.value; std::vector<const void *> arguments; unsigned index=0;
    for (auto &requirement:descriptor->getConditionalRequirements())
      if (requirement.Flags.hasKeyArgument()) arguments.push_back((const void *)table[-1-static_cast<int>(index++)]);
    auto mode=const_cast<uint32_t *>(hao_witness_runtime.mode);
    auto saved=__atomic_load_n(mode,__ATOMIC_RELAXED);
    auto hits=witnessHits.load(),misses=witnessMisses.load();
    __atomic_store_n(mode,4,__ATOMIC_RELAXED);
    auto found=witness(descriptor,(const void *)row.key[1],arguments.data());
    __atomic_store_n(mode,saved,__ATOMIC_RELAXED);
    witnessPolicyPassed=found && found[0]==row.key[0] && witnessHits.load()==hits && witnessMisses.load()>misses;
    policyTested=true;
    if (!witnessPolicyPassed) failures++;
    break;
  }
  // Metatypes are a top-level cache: with the mode disabled they must still be served.
  for (auto &row:records) if (row.kind==2) {
    auto mode=const_cast<uint32_t *>(hao_metatype_runtime.mode);
    auto saved=__atomic_load_n(mode,__ATOMIC_RELAXED);
    __atomic_store_n(mode,4,__ATOMIC_RELAXED);
    auto found=metatype((const void *)row.key[1]);
    __atomic_store_n(mode,saved,__ATOMIC_RELAXED);
    metatypePolicy=found==(const void *)row.value ? 1 : 0;
    if (!metatypePolicy) failures++;
    break;
  }
  policyDisabled=policyTested && witnessPolicyPassed;
  // Wrappers are a top-level cache: with the mode disabled they must still be served.
  for (auto &row:records) if (row.kind==3) {
    auto mode=(uint32_t *)(base+WITNESS_MODE_OFFSET);
    auto saved=__atomic_load_n(mode,__ATOMIC_RELAXED);
    __atomic_store_n(mode,4,__ATOMIC_RELAXED);
    auto found=objcWrapper((const void *)row.key[1]);
    __atomic_store_n(mode,saved,__ATOMIC_RELAXED);
    wrapperPolicy=found==(const void *)row.value ? 1 : 0;
    if (!wrapperPolicy) failures++;
    break;
  }
  for (auto &row:records) if (row.kind==4) {
    bool any; const void *superclass; std::vector<const void *> protocols;
    existentialArguments(row.key,any,superclass,protocols);
    auto mode=(uint32_t *)(base+WITNESS_MODE_OFFSET);
    auto saved=__atomic_load_n(mode,__ATOMIC_RELAXED);
    __atomic_store_n(mode,4,__ATOMIC_RELAXED);
    auto found=existential(any,superclass,protocols.size(),protocols.data());
    __atomic_store_n(mode,saved,__ATOMIC_RELAXED);
    existentialPolicy=found==(const void *)row.value ? 1 : 0;
    if (!existentialPolicy) failures++;
    break;
  }
  for (auto &row:records) if (row.kind==5) {
    Word flags,diff; const void *const *params; const uint32_t *pflags; const void *result,*actor; uint32_t ext;
    functionFields((const Word *)row.value,flags,diff,params,pflags,result,actor,ext);
    auto mode=(uint32_t *)(base+WITNESS_MODE_OFFSET);
    auto saved=__atomic_load_n(mode,__ATOMIC_RELAXED);
    __atomic_store_n(mode,4,__ATOMIC_RELAXED);
    auto found=extendedFunction(flags,diff,params,pflags,result,actor,ext,nullptr);
    __atomic_store_n(mode,saved,__ATOMIC_RELAXED);
    functionPolicy=found==(const void *)row.value ? 1 : 0;
    if (!functionPolicy) failures++;
    break;
  }
  for (auto &row:records) if (row.kind==6) {
    auto value=(const swift::TupleTypeMetadata *)row.value;
    std::vector<const void *> elements;
    for (Word e=0;e<value->NumElements;e++) elements.push_back(value->getElement(e).Type);
    auto mode=(uint32_t *)(base+WITNESS_MODE_OFFSET);
    auto saved=__atomic_load_n(mode,__ATOMIC_RELAXED);
    __atomic_store_n(mode,4,__ATOMIC_RELAXED);
    auto found=tuple(0,elements.size(),elements.data(),value->Labels,nullptr);
    __atomic_store_n(mode,saved,__ATOMIC_RELAXED);
    tuplePolicy=found.value==(const void *)row.value ? 1 : 0;
    if (!tuplePolicy) failures++;
    break;
  }
#endif
  printf("{\"metatype_summary\":true,\"requests\":%u,\"resolved\":%u,\"value_operations\":%u,\"policy_served\":%s}\n",
         metatypes,metatypeResolved,metatypeValues,metatypePolicy<0?"null":metatypePolicy?"true":"false");
  printf("{\"objc_wrapper_summary\":true,\"requests\":%u,\"resolved\":%u,\"classes\":%u,\"policy_served\":%s}\n",
         wrappers,wrapperResolved,wrapperClasses,wrapperPolicy<0?"null":wrapperPolicy?"true":"false");
  printf("{\"existential_summary\":true,\"requests\":%u,\"resolved\":%u,\"layouts\":%u,\"policy_served\":%s}\n",
         existentials,existentialResolved,existentialLayouts,existentialPolicy<0?"null":existentialPolicy?"true":"false");
  printf("{\"function_summary\":true,\"requests\":%u,\"resolved\":%u,\"entries\":%u,\"argument_aliases\":%u,\"policy_served\":%s}\n",
         functions,functionResolved,functionEntries,functionArgumentAliases,functionPolicy<0?"null":functionPolicy?"true":"false");
  printf("{\"tuple_summary\":true,\"requests\":%u,\"resolved\":%u,\"states\":%u,\"argument_aliases\":%u,\"policy_served\":%s}\n",
         tuples,tupleResolved,tupleStates,tupleArgumentAliases,tuplePolicy<0?"null":tuplePolicy?"true":"false");
  printf("{\"complete\":true,\"metadata_requests\":%u,\"metadata_names\":%u,\"witness_requests\":%u,"
         "\"ordinary_requests\":%u,\"ordinary_adopted\":%u,\"ordinary_validated\":%u,\"ordinary_fallbacks\":%u,\"ordinary_variants\":%u,\"metadata_hits\":%u,\"witness_hits\":%u,"
         "\"installed\":%s,\"metadata_fallbacks\":%u,\"witness_fallbacks\":%u,\"runtime_policy\":%s,\"policy_disabled_fallback\":%s,\"failures\":%u}\n",
         directMetadata,named,directWitness,ordinary,adopted,ordinaryValidated,ordinaryFallbacks,ordinaryVariants,metadataHits.load(),witnessHits.load(),installed?"true":"false",metadataMisses.load(),witnessMisses.load(),runtimePolicy?"true":"false",policyDisabled?"true":"false",failures);
  // Keep hooks and backing storage alive until process exit: Swift may retain
  // these canonical identities in its own caches after a successful lookup.
  return failures?1:0;
}
