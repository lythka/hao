// Transport-only bridge: the caller owns bytes/pointer/symbol decoding;
// upstream Swift owns reflection, opaque type resolution and substitution.
#include "swift/RemoteInspection/ReflectionContext.h"
#include "llvm/Support/FormatVariadic.h"
#include "resolve-type.h"
#include "scan-json.h"

using namespace swift;
using namespace swift::remote;
using namespace swift::reflection;

extern "C" {
typedef int (*ReadBytes)(uint64_t, uint64_t, void *);
typedef uint64_t (*ReadPointer)(uint64_t, uint64_t);
typedef uint64_t (*FindSymbol)(const char *, size_t);
struct ViewLayout {
  uint8_t pointerSize, objcInterop, objcReservedLowBits;
  uint64_t leastValidPointer, pointerAuthMask;
};
}

class ViewReader final : public MemoryReader {
  ReadBytes read;
  ReadPointer pointer;
  FindSymbol symbol;
  ViewLayout layout;
public:
  ViewReader(ReadBytes r, ReadPointer p, FindSymbol s, ViewLayout l)
      : read(r), pointer(p), symbol(s), layout(l) {}
  bool queryDataLayout(DataLayoutQueryType kind, void *, void *out) override {
    switch (kind) {
    case DLQ_GetPointerSize: case DLQ_GetSizeSize:
      *static_cast<uint8_t *>(out) = layout.pointerSize; return true;
    case DLQ_GetObjCReservedLowBits:
      *static_cast<uint8_t *>(out) = layout.objcReservedLowBits; return true;
    case DLQ_GetObjCInteropIsEnabled:
      *static_cast<bool *>(out) = layout.objcInterop; return true;
    case DLQ_GetLeastValidPointerValue:
      *static_cast<uint64_t *>(out) = layout.leastValidPointer; return true;
    case DLQ_GetPtrAuthMask:
      if (layout.pointerSize == 4) *static_cast<uint32_t *>(out) = layout.pointerAuthMask;
      else *static_cast<uint64_t *>(out) = layout.pointerAuthMask;
      return true;
    }
    return false;
  }
  bool readBytes(RemoteAddress address, uint8_t *out, uint64_t size) override {
    return read(address.getRawAddress(), size, out);
  }
  bool readString(RemoteAddress address, std::string &out) override {
    out.clear();
    char c;
    while (read(address.getRawAddress()+out.size(), 1, &c)) {
      if (!c) return true;
      out.push_back(c);
    }
    return false;
  }
  RemoteAddress getSymbolAddress(const std::string &name) override {
    return RemoteAddress(symbol(name.data(), name.size()), RemoteAddress::DefaultAddressSpace);
  }
  RemoteAbsolutePointer resolvePointer(RemoteAddress address, uint64_t value) override {
    return RemoteAbsolutePointer(RemoteAddress(pointer(address.getRawAddress(), value), RemoteAddress::DefaultAddressSpace));
  }
  bool readRemoteAddressImpl(RemoteAddress address, RemoteAddress &out, size_t size) override {
    uint64_t value = 0;
    if (!read(address.getRawAddress(), size, &value)) return false;
    out = RemoteAddress(pointer(address.getRawAddress(), value), address.getAddressSpace());
    return true;
  }
};

struct View {
  virtual ~View() = default;
  virtual bool add(uint64_t address) = 0;
  virtual TypeRefBuilder &builder() = 0;
  virtual llvm::json::Object opaque(uint64_t address) = 0;
  virtual llvm::json::Object inventory(const char *architecture) = 0;
};
template <template <typename> class Interop, unsigned Size> struct ContextView final : View {
  using Runtime = External<Interop<RuntimeTarget<Size>>>;
  ReflectionContext<Runtime> context;
  ContextView(std::shared_ptr<ViewReader> reader) : context(reader) {}
  bool add(uint64_t address) override { return context.addImage(RemoteAddress(address, RemoteAddress::DefaultAddressSpace)).has_value(); }
  TypeRefBuilder &builder() override { return context.getBuilder(); }
  llvm::json::Object inventory(const char *architecture) override {
    auto &b = builder();
    auto result = reflectionJSON(b.collectFieldTypes(std::nullopt),
                                 b.template collectAssociatedTypes<Interop, Size>(std::nullopt),
                                 b.template collectAllConformances<Interop, Size>(), architecture);
    result["type_references"] = typeReferences(b);
    return result;
  }
  llvm::json::Object opaque(uint64_t address) override {
    using namespace llvm;
    auto ref = context.readContextDescriptor(RemoteAddress(address, RemoteAddress::DefaultAddressSpace));
    if (!ref || ref->getKind() != ContextDescriptorKind::OpaqueType)
      return json::Object{{"error", "upstream could not read opaque descriptor"}};
    auto *descriptor = cast<TargetOpaqueTypeDescriptor<Runtime>>(ref.getLocalBuffer());
    auto parent = context.readParentContext(ref);
    if (!parent || !*parent || !parent->isResolved())
      return json::Object{{"error", "opaque parent context unavailable"}};
    auto scope = parent->getResolved();
    auto generic = scope->getGenericContext();
    json::Array params, requirements;
    if (generic) for (auto param : generic->getGenericParams())
      params.push_back(json::Object{{"kind", unsigned(param.getKind())},
                                   {"key", param.hasKeyArgument()}});
    if (generic) for (const auto &req : generic->getGenericRequirements()) {
      json::Object row{{"kind", unsigned(req.Flags.getKind())},
                       {"key", req.Flags.hasKeyArgument()},
                       {"pack", req.Flags.isPackRequirement()},
                       {"value", req.Flags.isValueRequirement()}};
      auto &builder = context.getBuilder();
      auto typeRef = builder.readTypeRef(scope, req.Param);
      if (!typeRef) return json::Object{{"error", "upstream could not read requirement subject"}};
      row["subject_address"] = typeRef.getRemoteAddress().getRawAddress();
      row["subject_length"] = builder.getTypeRefString(typeRef).size();
      auto node = builder.demangleTypeRef(typeRef);
      if (node) {
        auto name = Demangle::mangleNode(node);
        if (name.isSuccess()) row["subject"] = name.result();
      }
      if (req.Flags.getKind() == GenericRequirementKind::Protocol) {
        auto proto = context.readGenericRequirementProtocol(scope, req);
        row["objc"] = proto.isObjC();
        if (!proto.isObjC()) row["protocol"] = proto.getSwiftProtocol().getRawAddress();
      }
      requirements.push_back(std::move(row));
    }
    return json::Object{{"address", address},
      {"context", scope.getRemoteAddress().getRawAddress()},
      {"underlying_types", descriptor->getNumUnderlyingTypeArguments()},
      {"key_arguments", generic ? generic->getGenericContextHeader().NumKeyArguments : 0},
      {"flags", generic ? generic->getGenericContextHeader().Flags.getIntValue() : 0},
      {"parameters", std::move(params)}, {"requirements", std::move(requirements)}};
  }
};

extern "C" void *swift_view_create(ReadBytes read, ReadPointer pointer, FindSymbol symbol,
                                    ViewLayout layout) {
  auto reader = std::make_shared<ViewReader>(read, pointer, symbol, layout);
#define MAKE(INTEROP, SIZE) new ContextView<INTEROP, SIZE>(reader)
  if (layout.pointerSize == 8)
    return layout.objcInterop ? static_cast<View *>(MAKE(WithObjCInterop, 8)) : MAKE(NoObjCInterop, 8);
  if (layout.pointerSize == 4)
    return layout.objcInterop ? static_cast<View *>(MAKE(WithObjCInterop, 4)) : MAKE(NoObjCInterop, 4);
  return nullptr;
#undef MAKE
}
extern "C" int swift_view_add_image(void *view, uint64_t address) {
  return static_cast<View *>(view)->add(address);
}
extern "C" char *swift_view_resolve(void *view, const char *name, size_t length) {
  auto result = resolveSwiftType(static_cast<View *>(view)->builder(), llvm::StringRef(name, length));
  return strdup(llvm::formatv("{0}", llvm::json::Value(std::move(result))).str().c_str());
}
extern "C" void swift_view_free_result(char *result) { free(result); }
extern "C" char *swift_view_opaque(void *view, uint64_t address) {
  return strdup(llvm::formatv("{0}", llvm::json::Value(static_cast<View *>(view)->opaque(address))).str().c_str());
}
extern "C" void swift_view_destroy(void *view) { delete static_cast<View *>(view); }

extern "C" char *swift_view_inventory(void *view, const char *architecture) {
  auto result = static_cast<View *>(view)->inventory(architecture);
  return strdup(llvm::formatv("{0}", llvm::json::Value(std::move(result))).str().c_str());
}
