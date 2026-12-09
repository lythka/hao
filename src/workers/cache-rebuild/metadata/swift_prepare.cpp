#include "swift_prepare.h"
#include "../core/json.h"
#include "../core/macho.h"
#include "../worker.h"
#include <algorithm>
#include <array>
#include <cstring>
#include <dlfcn.h>
#include <filesystem>
#include <map>
#include <set>
#include <unordered_map>
#include <unordered_set>

namespace metadata {

namespace fs = std::filesystem;
namespace json = cache::json;
using cache::add;
using cache::Family;
using cache::Span;

namespace {

void require(bool ok, const char *reason, const std::string &detail = {}) {
  if (!ok)
    cache::refuse(reason, detail);
}

template <class T> void appendPOD(std::string &out, const T &v) {
  out.append(reinterpret_cast<const char *>(&v), sizeof(T));
}

uint8_t hexNib(char c) {
  if (c >= '0' && c <= '9')
    return uint8_t(c - '0');
  if (c >= 'a' && c <= 'f')
    return uint8_t(c - 'a' + 10);
  if (c >= 'A' && c <= 'F')
    return uint8_t(c - 'A' + 10);
  cache::refuse("bad-hex");
}

std::string parseHex(std::string_view hex) {
  require((hex.size() & 1) == 0, "bad-hex-length");
  std::string out(hex.size() / 2, '\0');
  for (size_t i = 0; i < out.size(); ++i)
    out[i] = char((hexNib(hex[2 * i]) << 4) | hexNib(hex[2 * i + 1]));
  return out;
}

std::string hexAddr(uint64_t v) {
  char buf[32];
  std::snprintf(buf, sizeof buf, "0x%llx", static_cast<unsigned long long>(v));
  return buf;
}

using Key = std::vector<uint64_t>;
using EntryMap = std::map<Key, std::vector<uint64_t>>;

struct PointerTableData {
  std::vector<std::pair<Key, std::vector<uint64_t>>> ordered;
  EntryMap map;
};

struct SwiftRootsInfo {
  uint64_t base = 0, table = 0, swiftPointer = 0, dyldOffset = 0, headerAddr = 0;
  std::vector<uint64_t> pointerTables;
};

// Independent pointer-keyed Swift hash table reader (swift_refs.py:read_table kind='pointer').
PointerTableData readPointerTable(const std::function<Span(uint64_t, uint64_t)> &read, uint64_t address) {
  Span head = read(address, 1056);
  uint32_t cap = head.u32(0), occ = head.u32(4), shift = head.u32(8), mask = head.u32(12),
           sentinel = head.u32(16), rounded = head.u32(20);
  require(cap > 0 && cap <= (1u << 22) && !(cap & (cap - 1)) && occ <= cap &&
              shift == 64u - unsigned(__builtin_ctz(cap)) && mask < (1u << 22) && !(mask & (mask + 1)) &&
              rounded == std::max(mask + 1, 4u) && sentinel == UINT32_MAX,
          "swift-ptr-hash-header");
  uint64_t offsetsAt = 1056ull + rounded + cap, byteSize = offsetsAt + 4ull * cap;
  Span prefix = read(address, byteSize);
  std::vector<uint32_t> starts;
  starts.reserve(occ);
  for (uint32_t i = 0; i < cap; ++i) {
    uint32_t o = prefix.u32(offsetsAt + 4ull * i);
    if (o != sentinel) {
      require(o >= byteSize && ((o - byteSize) % 16) == 0, "swift-ptr-bucket-offset");
      starts.push_back(o);
    }
  }
  require(starts.size() == occ, "swift-ptr-bucket-count");
  std::sort(starts.begin(), starts.end());
  for (size_t i = 0; i + 1 < starts.size(); ++i)
    require(starts[i] < starts[i + 1], "swift-ptr-bucket-alias");

  uint64_t end = starts.empty() ? byteSize : starts.back();
  if (!starts.empty()) {
    bool more = false;
    do {
      require((end - byteSize) / 16 < 1000000, "swift-ptr-row-limit");
      more = (read(add(address, end), 16).u64(8) >> 63) != 0;
      end += 16;
    } while (more);
  }
  Span data = read(address, end);
  PointerTableData out;
  out.ordered.reserve(starts.size());
  uint64_t expectedPos = byteSize;
  for (size_t gi = 0; gi < starts.size(); ++gi) {
    uint64_t pos = starts[gi], nxt = (gi + 1 < starts.size()) ? starts[gi + 1] : end;
    require(pos == expectedPos, "swift-ptr-hole");
    expectedPos = nxt;
    Key key;
    std::vector<uint64_t> vals;
    for (uint64_t p = pos; p < nxt; p += 16) {
      uint32_t koff = data.u32(p), kcnt = data.u32(p + 4);
      uint64_t raw = data.u64(p + 8);
      require(kcnt > 0 && kcnt <= 64 && (koff % 8) == 0 && koff >= end && bool(raw >> 63) == (p + 16 < nxt),
              "swift-ptr-row");
      Span kbytes = read(add(address, koff), 8ull * kcnt);
      Key rowKey(kcnt);
      for (uint32_t k = 0; k < kcnt; ++k)
        rowKey[k] = kbytes.u64(8ull * k);
      if (p == pos)
        key = std::move(rowKey);
      else
        require(key == rowKey, "swift-ptr-dup-key-changed");
      vals.push_back(raw & ((1ull << 63) - 1));
    }
    require(out.map.emplace(key, vals).second, "swift-ptr-dup-group");
    out.ordered.emplace_back(std::move(key), std::move(vals));
  }
  require(expectedPos == end, "swift-ptr-end");
  return out;
}

std::pair<PointerTableData, SwiftRootsInfo> readPointerEntries(const Family &family, const SwiftReferences &refs) {
  uint64_t hdrAddr = add(family.base, family.main().bytes().u64(376));
  Span hdr = family.read(hdrAddr, 104);
  require(hdr.u32(0) == 3 && hdr.u32(4) == 0, "swift-opt-header-version");
  uint64_t prespecOff = hdr.u64(32);
  require(prespecOff != 0, "swift-prespec-missing");
  std::vector<uint64_t> ptrTables;
  bool ended = false;
  for (size_t i = 0; i < 8; ++i) {
    uint64_t o = hdr.u64(40 + 8 * i);
    if (o) {
      require(!ended, "swift-ptr-table-gap");
      ptrTables.push_back(o);
    } else {
      ended = true;
    }
  }
  require(!ptrTables.empty(), "swift-ptr-table-empty");
  uint64_t dataAddr = add(family.base, prespecOff);
  Span abi = family.read(dataAddr, 8);
  require(abi.u32(0) == 1 && (abi.u32(4) == 4 || abi.u32(4) == 5), "swift-prespec-abi");
  uint64_t tableAddr = refs.ptr(dataAddr + 24);
  auto it = std::find(ptrTables.begin(), ptrTables.end(), tableAddr - family.base);
  require(it != ptrTables.end(), "swift-dyld-table-root-disagree");
  size_t slot = size_t(it - ptrTables.begin());
  auto decoded = readPointerTable([&](uint64_t a, uint64_t n) { return family.read(a, n); }, tableAddr);
  SwiftRootsInfo info{family.base, tableAddr, dataAddr + 24, hdrAddr + 40 + 8 * slot, hdrAddr, std::move(ptrTables)};
  return {std::move(decoded), std::move(info)};
}

// ---- Guest region + provider header v3 (guest_region.py) -----------------------------------------------------

uint64_t fnv1a64(Span data, size_t skipLo = 0, size_t skipHi = 0) {
  uint64_t h = 14695981039346656037ull;
  for (size_t i = 0; i < data.size; ++i) {
    uint8_t b = (i >= skipLo && i < skipHi) ? 0 : data.u8(i);
    h = (h ^ b) * 1099511628211ull;
  }
  return h;
}

std::string buildEmptyGuestRegion() {
  std::string out(64, '\0');
  std::memcpy(out.data(), "HAOSWRG\0", 8);
  uint32_t u32s[6] = {1, 2, 64, 1, 0, 0};
  std::memcpy(out.data() + 8, u32s, 24);
  uint64_t u64s[3] = {64, 64, 64};
  std::memcpy(out.data() + 32, u64s, 24);
  uint64_t h = fnv1a64(Span(out), 56, 64);
  std::memcpy(out.data() + 56, &h, 8);
  return out;
}

std::string buildProviderHeader(uint64_t regionOffset, uint64_t regionSize) {
  require((regionOffset != 0) == (regionSize != 0) && (regionOffset % 16) == 0 && regionSize <= (64ull << 20),
          "provider-header-bounds");
  std::string out;
  out.reserve(48);
  uint64_t magic = 0x315056444d535748ull, zero = 0;
  uint32_t ver = 3, sz = 48;
  appendPOD(out, magic);
  appendPOD(out, ver);
  appendPOD(out, sz);
  appendPOD(out, zero);
  appendPOD(out, regionOffset);
  appendPOD(out, regionSize);
  appendPOD(out, zero);
  return out;
}

// ---- LLVM x86_64 disassembler via pinned libhao-x86-disasm.dylib (x86.py) ------------------------------------

class X86Disasm {
  void *handle = nullptr;
  void *ctx = nullptr;
  using InitFn = void (*)();
  using CreateFn = void *(*)(const char *, void *, int, void *, void *);
  using InstFn = size_t (*)(void *, uint8_t *, uint64_t, uint64_t, char *, size_t);
  using DisposeFn = void (*)(void *);
  InstFn disasmFn = nullptr;
  DisposeFn disposeFn = nullptr;

public:
  struct Insn {
    uint64_t address = 0;
    std::vector<uint8_t> data;
    std::string text;
    uint64_t end() const { return address + data.size(); }
    std::optional<uint64_t> directTarget() const {
      if (data.size() == 5 && (data[0] == 0xe8 || data[0] == 0xe9)) {
        int32_t rel;
        std::memcpy(&rel, data.data() + 1, 4);
        return end() + uint64_t(int64_t(rel));
      }
      return std::nullopt;
    }
    std::optional<uint64_t> ripTarget() const {
      size_t pos = text.find("(%rip)");
      if (pos == std::string::npos)
        return std::nullopt;
      require(text.find("(%rip)", pos + 6) == std::string::npos, "multiple-rip-operands");
      size_t start = pos;
      while (start > 0) {
        char c = text[start - 1];
        bool ok = (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') || c == 'x' || c == 'X' ||
                  c == '-';
        if (!ok)
          break;
        --start;
      }
      int64_t disp = 0;
      if (start < pos) {
        std::string tok = text.substr(start, pos - start);
        disp = std::stoll(tok, nullptr, tok.find('x') != std::string::npos || tok.find('X') != std::string::npos ? 0 : 10);
      }
      return end() + uint64_t(disp);
    }
  };

  X86Disasm(const std::string &path, const std::string &sha256) {
    if (!sha256.empty())
      require(cache::MappedFile(path).sha256() == sha256, "disasm-lib-sha-differs", path);
    handle = dlopen(path.c_str(), RTLD_LAZY | RTLD_LOCAL);
    require(handle != nullptr, "disasm-dlopen-failed", path);
    auto init = reinterpret_cast<InitFn>(dlsym(handle, "lto_initialize_disassembler"));
    auto create = reinterpret_cast<CreateFn>(dlsym(handle, "LLVMCreateDisasm"));
    disasmFn = reinterpret_cast<InstFn>(dlsym(handle, "LLVMDisasmInstruction"));
    disposeFn = reinterpret_cast<DisposeFn>(dlsym(handle, "LLVMDisasmDispose"));
    require(init && create && disasmFn && disposeFn, "disasm-symbols-missing");
    init();
    ctx = create("x86_64-apple-macos", nullptr, 0, nullptr, nullptr);
    require(ctx != nullptr, "disasm-create-failed");
  }

  ~X86Disasm() {
    if (ctx && disposeFn)
      disposeFn(ctx);
    if (handle)
      dlclose(handle);
  }

  std::vector<Insn> interval(Span bytes, uint64_t addr) const {
    std::vector<Insn> out;
    size_t pos = 0;
    uint8_t buf[16];
    char txt[2048];
    while (pos < bytes.size) {
      size_t avail = std::min<size_t>(15, bytes.size - pos);
      std::memcpy(buf, bytes.data + pos, avail);
      size_t n = disasmFn(ctx, buf, avail, addr + pos, txt, sizeof txt);
      if (n == 0)
        break;
      require(n <= avail, "disasm-invalid-size");
      out.push_back({addr + pos, std::vector<uint8_t>(buf, buf + n), txt});
      pos += n;
    }
    return out;
  }
};

// ---- Runtime profile from cached libswiftCore/libdyld/libobjc/libpthread symbols -----------------------------

std::unordered_map<std::string, uint64_t> cachedSymbols(const Family &family, std::string_view imagePath) {
  auto it = std::find_if(family.images.begin(), family.images.end(),
                         [&](const cache::ImageEntry &e) { return e.path == imagePath; });
  require(it != family.images.end(), "runtime-image-missing", std::string(imagePath));
  uint64_t linkVm = 0, linkOff = 0;
  bool hasLink = false, hasSym = false;
  uint32_t symOff = 0, nsyms = 0, strOff = 0, strSz = 0;
  for (const auto &c : cache::cachedCommands(family, it->address)) {
    if (c.cmd == cache::LC_SEGMENT_64) {
      size_t n = 0;
      while (n < 16 && c.raw.u8(8 + n) != 0)
        ++n;
      if (std::string_view(reinterpret_cast<const char *>(c.raw.data + 8), n) == "__LINKEDIT") {
        linkVm = c.raw.u64(24);
        linkOff = c.raw.u64(40);
        hasLink = true;
      }
    } else if (c.cmd == cache::LC_SYMTAB) {
      symOff = c.raw.u32(8);
      nsyms = c.raw.u32(12);
      strOff = c.raw.u32(16);
      strSz = c.raw.u32(20);
      hasSym = true;
    }
  }
  require(hasLink && hasSym, "runtime-symtab-missing", std::string(imagePath));
  Span syms = family.read(linkVm + symOff - linkOff, 16ull * nsyms);
  Span strs = family.read(linkVm + strOff - linkOff, strSz);
  std::unordered_map<std::string, uint64_t> out;
  out.reserve(nsyms);
  for (uint32_t i = 0; i < nsyms; ++i) {
    uint32_t idx = syms.u32(16ull * i);
    uint64_t addr = syms.u64(16ull * i + 8);
    if (addr && idx < strSz) {
      const char *s = reinterpret_cast<const char *>(strs.data + idx);
      const void *nul = std::memchr(s, 0, strSz - idx);
      if (nul)
        out[std::string(s, static_cast<const char *>(nul) - s)] = addr;
    }
  }
  return out;
}

std::pair<std::string, uint64_t> uniqueSymbol(const std::unordered_map<std::string, uint64_t> &syms,
                                              std::string_view frag) {
  std::pair<std::string, uint64_t> found;
  size_t count = 0;
  for (const auto &[name, addr] : syms) {
    if (name.find(frag) != std::string::npos && name.find(".cold.") == std::string::npos) {
      found = {name, addr};
      ++count;
    }
  }
  require(count == 1, "unique-symbol-not-one", std::string(frag));
  return found;
}

struct RuntimeProfile {
  uint64_t base = 0, once = 0, mode = 0, initialize = 0, state = 0, metadataLookup = 0, overrideCallback = 0;
  uint64_t entry = 0, metatypeEntry = 0, objcWrapperEntry = 0, existentialEntry = 0, tupleEntry = 0;
  uint64_t neverDescriptor = 0, errorProtocol = 0, lookup = 0;
  uint32_t tupleEntryPrefix = 0;
  std::array<std::pair<std::string, uint64_t>, 8> functionEntries;
};

constexpr std::array<std::pair<const char *, const char *>, 8> kFunctionEntries = {{
    {"function", "_swift_getFunctionTypeMetadata"},
    {"function0", "_swift_getFunctionTypeMetadata0"},
    {"function1", "_swift_getFunctionTypeMetadata1"},
    {"function2", "_swift_getFunctionTypeMetadata2"},
    {"function3", "_swift_getFunctionTypeMetadata3"},
    {"function_differentiable", "_swift_getFunctionTypeMetadataDifferentiable"},
    {"function_global_actor", "_swift_getFunctionTypeMetadataGlobalActor"},
    {"function_extended", "_swift_getExtendedFunctionTypeMetadata"},
}};

RuntimeProfile readRuntimeProfile(const Family &family, const SwiftHelpers &helpers) {
  auto syms = cachedSymbols(family, "/usr/lib/swift/libswiftCore.dylib");
  auto dyld = cachedSymbols(family, "/usr/lib/system/libdyld.dylib");
  std::vector<uint64_t> sortedVals;
  sortedVals.reserve(syms.size());
  for (const auto &[_, v] : syms)
    sortedVals.push_back(v);
  std::sort(sortedVals.begin(), sortedVals.end());
  auto nextAddr = [&](uint64_t a) {
    auto it = std::upper_bound(sortedVals.begin(), sortedVals.end(), a);
    require(it != sortedVals.end(), "runtime-symbol-end");
    return *it;
  };

  X86Disasm dis(helpers.disasmLibPath, helpers.disasmLibSha256);
  auto [metaName, metaAddr] = uniqueSymbol(syms, "28getLibPrespecializedMetadataEP");
  auto [_, changedAddr] = uniqueSymbol(syms, "28libPrespecializedImageLoadedEv");
  auto [__, cbAddr] = uniqueSymbol(syms, "LazyI22LibPrespecializedStateE19defaultInitCallback");
  uint64_t initAddr = syms.at(metaName + ".cold.1");
  uint64_t stateAddr = syms.at("__ZL17LibPrespecialized");

  auto notifs = dis.interval(family.read(changedAddr, nextAddr(changedAddr) - changedAddr), changedAddr);
  std::vector<uint64_t> disables;
  for (const auto &i : notifs)
    if (i.data.size() >= 6 && i.data[0] == 0xc7 && i.data[1] == 0x05 && i.data[i.data.size() - 4] == 4 &&
        i.data[i.data.size() - 3] == 0 && i.data[i.data.size() - 2] == 0 && i.data[i.data.size() - 1] == 0)
      if (auto t = i.ripTarget())
        disables.push_back(*t);
  require(disables.size() == 1, "swift-override-mode-update");
  uint64_t modeAddr = disables[0];

  auto body = dis.interval(family.read(metaAddr, nextAddr(metaAddr) - metaAddr), metaAddr);
  std::vector<uint64_t> checks;
  bool readsMode = false, callsInit = false;
  for (const auto &i : body) {
    if (i.data.size() >= 4 && i.data[0] == 0x48 && i.data[1] == 0x83 && i.data[2] == 0x3d && i.data.back() == 0xff)
      if (auto t = i.ripTarget())
        checks.push_back(*t);
    if (i.data.size() >= 2 && i.data[0] == 0x8b && i.data[1] == 0x05 && i.ripTarget() == modeAddr)
      readsMode = true;
    if (i.directTarget() == initAddr)
      callsInit = true;
  }
  require(checks.size() == 1 && readsMode && callsInit, "swift-lazy-init-check");
  uint64_t onceAddr = checks[0];

  auto initIns = dis.interval(family.read(initAddr, nextAddr(initAddr) - initAddr), initAddr);
  std::map<std::array<uint8_t, 3>, uint64_t> args;
  for (const auto &i : initIns)
    if (i.data.size() >= 3 && i.data[0] == 0x48 && i.data[1] == 0x8d)
      if (auto t = i.ripTarget())
        args[{i.data[0], i.data[1], i.data[2]}] = *t;
  require(args.size() == 3 && args[{0x48, 0x8d, 0x3d}] == onceAddr && args[{0x48, 0x8d, 0x35}] == stateAddr &&
              args[{0x48, 0x8d, 0x15}] == cbAddr,
          "swift-outlined-lazy-init-args");

  // tuple_entry_prefix
  uint64_t checkStart = 0;
  for (const auto &[name, addr] : syms)
    if (name.rfind("__ZL22performOnMetadataCache", 0) == 0 && name.find("swift_checkMetadataState") != std::string::npos &&
        name.find(".cold.") == std::string::npos) {
      checkStart = addr;
      break;
    }
  require(checkStart != 0, "swift-tuple-check-fn-missing");
  auto checkBody = dis.interval(family.read(checkStart, nextAddr(checkStart) - checkStart), checkStart);
  size_t cmpIdx = SIZE_MAX;
  for (size_t i = 0; i < checkBody.size(); ++i)
    if (checkBody[i].text.find("cmpq") != std::string::npos && checkBody[i].text.find("$769,") != std::string::npos) {
      cmpIdx = i;
      break;
    }
  require(cmpIdx != SIZE_MAX, "swift-tuple-cmp-missing");
  std::vector<uint32_t> adds;
  for (size_t i = cmpIdx; i < std::min(checkBody.size(), cmpIdx + 16); ++i) {
    const auto &ins = checkBody[i];
    if (ins.text.find("addq") != std::string::npos) {
      size_t p = ins.text.find("$-");
      if (p != std::string::npos) {
        size_t q = ins.text.find(", %r", p + 2);
        if (q != std::string::npos)
          adds.push_back(uint32_t(std::stoul(ins.text.substr(p + 2, q - (p + 2)))));
      }
    }
    if (ins.directTarget() && ins.data[0] == 0xe8)
      break;
  }
  require(adds.size() == 1, "swift-tuple-entry-prefix");

  RuntimeProfile prof;
  prof.base = family.base;
  prof.once = onceAddr;
  prof.mode = modeAddr;
  prof.initialize = initAddr;
  prof.state = stateAddr;
  prof.metadataLookup = metaAddr;
  prof.overrideCallback = changedAddr;
  prof.entry = uniqueSymbol(syms, "16_getWitnessTableEP").second;
  prof.metatypeEntry = syms.at("_swift_getMetatypeMetadata");
  prof.objcWrapperEntry = syms.at("_swift_getObjCClassMetadata");
  prof.existentialEntry = syms.at("_swift_getExistentialTypeMetadata");
  prof.tupleEntry = syms.at("_swift_getTupleTypeMetadata");
  prof.neverDescriptor = syms.at("_$ss5NeverOMn");
  prof.errorProtocol = syms.at("_$ss5ErrorMp");
  prof.lookup = dyld.at("__dyld_find_pointer_hash_table_entry");
  prof.tupleEntryPrefix = adds[0];
  for (size_t i = 0; i < kFunctionEntries.size(); ++i)
    prof.functionEntries[i] = {kFunctionEntries[i].first, syms.at(kFunctionEntries[i].second)};
  return prof;
}

std::pair<std::string, std::map<std::string, uint64_t>>
emitWitnessTemplate(const std::string &templatePath, const std::string &templateSha, const std::string &objPath,
                    const std::string &objSha, uint64_t codeAddr, uint64_t dataAddr) {
  cache::MappedFile tplFile(templatePath);
  if (!templateSha.empty())
    require(tplFile.sha256() == templateSha, "witness-template-sha-differs");
  cache::MappedFile objFile(objPath);
  std::string actualObjSha = objFile.sha256();
  if (!objSha.empty())
    require(actualObjSha == objSha, "runtime-obj-sha-differs");
  json::Value rec =
      json::parse(std::string_view(reinterpret_cast<const char *>(tplFile.bytes().data), tplFile.bytes().size));
  require(rec.at("schema").u64() == 1 && rec.at("object_sha256").str() == actualObjSha, "witness-template-obj-differs");
  std::string blob = parseHex(rec.at("text").str());
  require((codeAddr % 4096) == 0 && (dataAddr % 4096) == 0 && dataAddr >= codeAddr + blob.size(),
          "witness-placement-invalid");
  int64_t dCode = int64_t(codeAddr - rec.at("code").u64());
  int64_t dData = int64_t(dataAddr - rec.at("data").u64());
  for (const auto &row : rec.at("address_fields").list()) {
    size_t off = size_t(row.list().at(0).u64());
    int64_t delta = (row.list().at(1).str() == "code") ? dCode : dData;
    uint64_t val;
    std::memcpy(&val, blob.data() + off, 8);
    val = uint64_t(int64_t(val) + delta);
    std::memcpy(blob.data() + off, &val, 8);
  }
  for (const auto &row : rec.at("data_relocations").list()) {
    size_t off = size_t(row.u64());
    int32_t cur;
    std::memcpy(&cur, blob.data() + off, 4);
    int64_t nw = int64_t(cur) + dData - dCode;
    require(nw >= -(1ll << 31) && nw < (1ll << 31), "witness-data-reloc-range");
    int32_t out = int32_t(nw);
    std::memcpy(blob.data() + off, &out, 4);
  }
  uint64_t origData = rec.at("data").u64();
  std::map<std::string, uint64_t> syms;
  for (const auto &[k, v] : rec.at("symbols").dict().members()) {
    uint64_t val = v.u64();
    syms[k] = uint64_t(int64_t(val) + (val >= origData ? dData : dCode));
  }
  return {std::move(blob), std::move(syms)};
}

std::string emitSwiftTable(const EntryMap &entries, const std::string &writerPath, const fs::path &dir,
                           bool keepArtifacts) {
  fs::create_directories(dir);
  std::string raw;
  raw.reserve(8 + entries.size() * 48);
  uint32_t magic = 0x31545753u, count = uint32_t(entries.size());
  appendPOD(raw, magic);
  appendPOD(raw, count);
  for (const auto &[key, vals] : entries) {
    uint32_t kl = uint32_t(key.size()), vl = uint32_t(vals.size());
    appendPOD(raw, kl);
    appendPOD(raw, vl);
    for (uint64_t w : key)
      appendPOD(raw, w);
    for (uint64_t w : vals)
      appendPOD(raw, w);
  }
  fs::path inPath = dir / "table.input", outPath = dir / "table.bin";
  worker::writeNew(inPath.string(), raw);
  auto proc = worker::runProcess({writerPath, inPath.string(), outPath.string()});
  require(proc.code == 0, "swift-table-writer-failed", proc.err);
  std::string blob = cache::readFile(outPath.string(), 1u << 29);
  auto decoded = readPointerTable([&](uint64_t a, uint64_t n) { return Span(blob).sub(a, n); }, 0);
  require(decoded.map == entries, "swift-table-roundtrip-differs");
  if (!keepArtifacts) {
    fs::remove(inPath);
    fs::remove(outPath);
  }
  return blob;
}

struct ClassTableLayout {
  uint64_t classes = 0, states = 0, owners = 0, imageInfo = 0, globalStarts = 0, globalPairs = 0, end = 0;
};

ClassTableLayout computeClassTable(uint64_t addr, size_t count, size_t globalsCount) {
  ClassTableLayout l;
  l.classes = addr;
  l.states = addr + 8 * count;
  l.owners = (l.states + 4 * count + 7) & ~7ull;
  l.imageInfo = l.owners + 8 * count;
  l.end = l.imageInfo + 8;
  if (globalsCount) {
    l.globalStarts = l.end;
    l.globalPairs = (l.globalStarts + 4 * (count + 1) + 7) & ~7ull;
    l.end = l.globalPairs + 16 * globalsCount;
  }
  return l;
}

} // namespace

SwiftSizing computeSwiftSizing(const Catalog &cat, const Family &candidate, const SwiftReferences &refs,
                               const SwiftHelpers &helpers, const std::string &scratchDir) {
  if (!helpers.tableWriterSha256.empty())
    require(cache::MappedFile(helpers.tableWriterPath).sha256() == helpers.tableWriterSha256, "swift-writer-sha");
  auto [origTable, _] = readPointerEntries(candidate, refs);
  uint64_t metaSize = 0;
  auto addRowSize = [&](const CatalogRecord &r) {
    bool hasUnaligned = false;
    for (const auto &p : r.pointers)
      if ((p.offset % 8) != 0) {
        hasUnaligned = true;
        break;
      }
    metaSize += r.data.size() + (hasUnaligned ? 4096ull : 0ull);
  };
  for (const auto &r : cat.records)
    addRowSize(r);
  for (const auto &w : cat.witnesses)
    addRowSize(w);

  struct Counts {
    uint64_t keys = 0, words = 0, values = 0;
  };
  std::map<std::string, Counts> counts;
  Counts &mc = counts["metadata"];
  mc.keys = origTable.ordered.size();
  for (const auto &[k, v] : origTable.ordered) {
    mc.words += k.size();
    mc.values += v.size();
  }
  bool hasNormalized = false;
  size_t metatypes = 0, classes = 0;
  for (const auto &r : cat.records) {
    std::string_view rk = cat.str(r.recordKind);
    bool ck = isConstructorKind(rk);
    Counts &c = counts[ck ? "metatype" : "metadata"];
    ++c.keys;
    c.words += r.key.size();
    ++c.values;
    if (ck)
      ++metatypes;
    if (rk == "generic-class")
      ++classes;
    if (r.typeArguments >= 0 && r.key.size() > size_t(r.typeArguments + 1))
      hasNormalized = true;
  }
  for (const auto &w : cat.witnesses) {
    Counts &c = counts["witness"];
    ++c.keys;
    c.words += w.key.size();
    ++c.values;
  }
  if (hasNormalized)
    counts["normalized"] = counts["metadata"];

  std::map<std::string, uint64_t> tableBytes;
  for (const auto &[kind, c] : counts) {
    if (!c.keys)
      continue;
    auto proc = worker::runProcess({helpers.tableWriterPath, "--reserve", std::to_string(c.keys),
                                    std::to_string(c.words), std::to_string(c.values)});
    require(proc.code == 0, "swift-table-reserve-failed", proc.err);
    tableBytes[kind] = json::parse(proc.out).at("bytes").u64();
  }
  (void)scratchDir;

  SwiftSizing out;
  out.sizes["swift_metadata"] = metaSize;
  out.sizes["swift_table"] = tableBytes.at("metadata");

  if (!cat.witnesses.empty() || metatypes > 0) {
    out.codeAnchor = readRuntimeProfile(candidate, helpers).entry;
    out.sizes["swift_witness_table"] = tableBytes.count("witness") ? tableBytes["witness"] : 0;
    out.sizes["swift_runtime_code"] = 16384;
    out.sizes["swift_runtime_data"] = 4096;
    out.sizes["swift_guest_records"] = std::max<uint64_t>(4096, buildEmptyGuestRegion().size() + 16 * 64);
    if (metatypes)
      out.sizes["swift_metatype_table"] = tableBytes.at("metatype");
    if (classes) {
      out.sizes["swift_runtime_data"] += 20 * classes + 24;
      size_t named = 0;
      for (const auto &r : cat.records) {
        if (cat.str(r.recordKind) == "generic-class") {
          ClassLayout cl = readClassLayout(candidate, refs.decode(cat, r.key.at(0)));
          named += fieldOffsetGlobals(candidate, refs, cl).size();
        }
      }
      out.sizes["swift_runtime_data"] += 4 * (classes + 1) + 8 + 16 * named;
    }
    if (tableBytes.count("normalized")) {
      out.sizes["swift_normalized_table"] = tableBytes.at("normalized");
      std::set<std::tuple<uint8_t, uint32_t, uint32_t, uint32_t, uint32_t, int64_t, bool>> descs;
      for (const auto &r : cat.records) {
        if (r.typeArguments >= 0 && r.key.size() > size_t(r.typeArguments + 1)) {
          const auto &ref = r.key[0];
          descs.emplace(uint8_t(ref.kind), ref.s0, ref.s1, ref.s2, ref.s3, ref.val, ref.executable);
        }
      }
      out.sizes["swift_runtime_data"] += 16 * descs.size();
    }
  }
  return out;
}

SwiftPrepareResult prepareSwift(Catalog &cat, const Family &candidate, const SwiftReferences &refs,
                                const assemble::MetadataLayout &layout, const SwiftHelpers &helpers,
                                const std::string &scratchDir, bool keepArtifacts) {
  if (!helpers.tableWriterSha256.empty())
    require(cache::MappedFile(helpers.tableWriterPath).sha256() == helpers.tableWriterSha256, "swift-writer-sha");
  if (!helpers.relocateSha256.empty())
    require(cache::MappedFile(helpers.relocatePath).sha256() == helpers.relocateSha256, "relocate-sha");

  SwiftPrepareResult out;
  out.changedInitializers = normalizeWitnessInitializers(cat, candidate, refs);
  checkClassEdgeViolations(cat);

  // 1. Materialize dependencies in exact Kahn wave order (swift_graph.py:_materialize_records).
  uint64_t allocAddr = layout.slots.at("swift_metadata").address;
  auto [origTable, roots] = readPointerEntries(candidate, refs);
  uint64_t base = roots.base;
  EntryMap entries = origTable.map, witnessEntries, metatypeEntries;
  std::map<Key, uint64_t> packEntries;
  out.originalKeys = origTable.ordered.size();

  // Build layouts map (descriptorOff -> type_arguments) & seed canonical map from original entries in order.
  std::unordered_map<uint64_t, uint32_t> layouts;
  for (const auto &r : cat.records) {
    std::string_view rk = cat.str(r.recordKind);
    if (r.typeArguments >= 0 && rk != "metadata-pack" && rk != "witness-pack")
      layouts[refs.decode(cat, r.key.at(0)) - base] = uint32_t(r.typeArguments);
  }
  std::unordered_map<uint64_t, uint64_t> witnessDescCache;
  auto witnessDesc = [&](uint64_t off) {
    auto it = witnessDescCache.find(off);
    if (it != witnessDescCache.end())
      return it->second;
    uint64_t d = refs.ptr(add(base, off)) - base;
    witnessDescCache[off] = d;
    return d;
  };
  auto runtimeKey = [&](const Key &k) -> std::optional<Key> {
    auto it = layouts.find(k[0]);
    if (it == layouts.end())
      return std::nullopt;
    uint32_t cnt = it->second;
    Key sem;
    sem.reserve(k.size());
    for (size_t i = 0; i < std::min<size_t>(k.size(), 1 + cnt); ++i)
      sem.push_back(k[i]);
    for (size_t i = 1 + cnt; i < k.size(); ++i)
      sem.push_back(witnessDesc(k[i]));
    return sem;
  };
  std::map<Key, uint64_t> canonical;
  for (const auto &[k, vals] : origTable.ordered) {
    if (vals.size() == 1)
      if (auto sem = runtimeKey(k))
        canonical.emplace(*sem, add(base, vals[0]));
  }

  size_t totalRows = cat.records.size() + cat.witnesses.size();
  auto getRow = [&](size_t idx) -> const CatalogRecord & {
    return idx < cat.records.size() ? cat.records[idx] : cat.witnesses[idx - cat.records.size()];
  };
  std::unordered_set<uint32_t> seenIds;
  std::vector<size_t> pending;
  pending.reserve(totalRows);
  for (size_t i = 0; i < totalRows; ++i) {
    require(seenIds.insert(getRow(i).effectiveId()).second, "dup-swift-catalog-id");
    pending.push_back(i);
  }
  require(!pending.empty(), "empty-swift-catalog");

  std::unordered_map<uint32_t, uint64_t> resolved;
  resolved.reserve(totalRows * 2);
  auto decodeRef = [&](const CatalogRef &ref, size_t start = 0) -> uint64_t {
    if (ref.kind == CatalogRef::Owned)
      return uint64_t(int64_t(resolved.at(ref.s0)) + (ref.hasAddend ? ref.val : 0));
    if (ref.kind == CatalogRef::Local)
      return allocAddr + start + uint64_t(ref.val);
    return refs.decode(cat, ref);
  };

  struct MatRecord {
    uint64_t address = 0;
    Key key;
    std::string_view rk;
    bool isWitness = false, existing = false, canonicalAlias = false;
  };
  std::vector<MatRecord> matRecords;
  matRecords.reserve(totalRows);
  std::string metaData;
  metaData.reserve(32ull << 20);
  std::vector<assemble::NewPointer> metaPtrs;
  metaPtrs.reserve(2500000);
  std::set<std::string> presentKinds;

  while (!pending.empty()) {
    worker::running();
    std::vector<size_t> ready, nextPending;
    nextPending.reserve(pending.size());
    for (size_t idx : pending) {
      const auto &r = getRow(idx);
      bool ok = true;
      for (const auto &ref : r.key)
        if (ref.kind == CatalogRef::Owned && !resolved.count(ref.s0)) {
          ok = false;
          break;
        }
      if (ok)
        for (const auto &p : r.pointers)
          if (p.ref.kind == CatalogRef::Owned && !resolved.count(p.ref.s0)) {
            ok = false;
            break;
          }
      if (ok)
        ready.push_back(idx);
      else
        nextPending.push_back(idx);
    }
    require(!ready.empty(), "cyclic-swift-dependency");
    pending = std::move(nextPending);

    for (size_t idx : ready) {
      const auto &r = getRow(idx);
      bool isWitness = idx >= cat.records.size();
      std::string_view rk = cat.str(r.recordKind);
      uint32_t eid = r.effectiveId();
      if (rk == "metadata-pack" || rk == "witness-pack") {
        Key key;
        key.reserve(r.key.size());
        for (const auto &ref : r.key)
          key.push_back(decodeRef(ref) - base);
        if (auto it = packEntries.find(key); it != packEntries.end()) {
          resolved[eid] = it->second;
          matRecords.push_back({it->second, std::move(key), rk, false, true, false});
          continue;
        }
        size_t cnt = key.size() - 1;
        require(r.metadataOffset == 0 && r.data.size() == 8 * (1 + cnt) && Span(r.data).u64(0) == cnt &&
                    r.pointers.size() == cnt,
                "swift-pack-allocation");
        size_t start = metaData.size();
        metaData.append(r.data);
        for (const auto &p : r.pointers)
          metaPtrs.push_back({allocAddr + start + p.offset, decodeRef(p.ref, start)});
        uint64_t addr = allocAddr + start + 8 + 1;
        resolved[eid] = addr;
        packEntries[key] = addr;
        metatypeEntries[key] = {addr - base};
        matRecords.push_back({addr, std::move(key), rk, false, false, false});
        continue;
      }

      bool ck = isConstructorKind(rk);
      if (ck)
        presentKinds.insert(std::string(rk));
      EntryMap &table = isWitness ? witnessEntries : (ck ? metatypeEntries : entries);
      Key key;
      key.reserve(r.key.size());
      for (const auto &ref : r.key)
        key.push_back(decodeRef(ref) - base);
      if (isWitness)
        require(key.size() == 2 && rk == "protocol-witness", "swift-witness-identity");
      std::optional<Key> sem = (!isWitness && !ck) ? runtimeKey(key) : std::nullopt;
      bool alias = !table.count(key) && sem && canonical.count(*sem);
      if (alias)
        table[key] = {canonical.at(*sem) - base};
      if (auto it = table.find(key); it != table.end()) {
        require(it->second.size() == 1, "ambiguous-existing-swift-metadata");
        uint64_t addr = add(base, it->second[0]);
        resolved[eid] = addr;
        if (isWitness)
          witnessDescCache[addr - base] = key[0];
        else if (sem)
          canonical.emplace(*sem, addr);
        matRecords.push_back({addr, std::move(key), rk, isWitness, true, alias});
        continue;
      }

      uint32_t pt = r.metadataOffset;
      require((r.data.size() % 8) == 0 && (pt % 8) == 0, "swift-blob-alignment");
      if (isWitness) {
        require(pt + 8 <= r.data.size(), "swift-witness-alloc");
        size_t df = 0;
        for (const auto &p : r.pointers)
          if (p.offset == pt) {
            require(decodeRef(p.ref) == add(base, key[0]), "swift-witness-desc-differs");
            ++df;
          }
        require(df == 1, "swift-witness-desc-missing");
      } else if (rk == "generic-class") {
        require(pt >= 16 && pt < r.data.size(), "swift-class-alloc");
      } else {
        uint32_t wantPt = (rk == "tuple") ? 112u : 16u;
        require(pt == wantPt && r.data.size() > pt + 8, "swift-value-alloc");
      }
      uint32_t padding = 4096;
      for (uint32_t pad = 0; pad < 4096; pad += 8) {
        bool ok = true;
        for (const auto &p : r.pointers)
          if (((allocAddr + metaData.size() + pad + p.offset) % 4096) > 4088) {
            ok = false;
            break;
          }
        if (ok) {
          padding = pad;
          break;
        }
      }
      require(padding < 4096, "swift-no-page-safe-placement");
      metaData.append(padding, '\0');
      size_t start = metaData.size();
      metaData.append(r.data);
      for (const auto &p : r.pointers) {
        require((p.offset % 4) == 0 && p.offset + 8 <= r.data.size(), "swift-ptr-oob");
        if (p.ref.kind == CatalogRef::Local)
          require(p.ref.val >= 0 && uint64_t(p.ref.val) < r.data.size(), "swift-local-ptr-oob");
        metaPtrs.push_back({allocAddr + start + p.offset, decodeRef(p.ref, start)});
      }
      uint64_t addr = allocAddr + start + pt;
      resolved[eid] = addr;
      table[key] = {addr - base};
      if (isWitness)
        witnessDescCache[addr - base] = key[0];
      else if (sem)
        canonical.emplace(*sem, addr);
      matRecords.push_back({addr, std::move(key), rk, isWitness, false, false});
    }
  }

  // Normalized entries & metadata shapes & sorted packs.
  EntryMap normalizedEntries;
  std::map<uint64_t, std::pair<uint32_t, uint32_t>> metadataShapes;
  for (const auto &[key, vals] : entries) {
    auto it = layouts.find(key[0]);
    if (it == layouts.end() || key.size() <= 1 + it->second)
      continue;
    uint32_t types = it->second, totalArgs = uint32_t(key.size() - 1);
    require(types < totalArgs && totalArgs <= 63, "swift-norm-arity");
    auto [sit, sins] = metadataShapes.emplace(key[0], std::make_pair(types, totalArgs));
    if (!sins)
      require(sit->second == std::make_pair(types, totalArgs), "swift-shape-inconsistent");
    Key sem = *runtimeKey(key);
    auto [nit, nins] = normalizedEntries.emplace(std::move(sem), vals);
    if (!nins)
      require(nit->second == vals, "swift-norm-conflict");
  }
  std::vector<std::pair<Key, uint64_t>> packPairs(packEntries.begin(), packEntries.end());
  std::sort(packPairs.begin(), packPairs.end(), [](const auto &a, const auto &b) {
    if (a.first.size() != b.first.size())
      return a.first.size() < b.first.size();
    return std::lexicographical_compare(a.first.begin() + 1, a.first.end(), b.first.begin() + 1, b.first.end());
  });
  std::vector<uint64_t> packs;
  packs.reserve(packPairs.size());
  for (const auto &[_, a] : packPairs)
    packs.push_back(a);

  // 2. Class registration & field offset globals (swift_dependency_install.py).
  std::set<uint64_t> classSet;
  uint64_t metaEnd = allocAddr + metaData.size();
  for (const auto &mr : matRecords) {
    if (mr.rk != "generic-class")
      continue;
    if (mr.address >= allocAddr && mr.address < metaEnd)
      classSet.insert(mr.address);
    else
      require(mr.existing && !mr.canonicalAlias && origTable.map.count(mr.key), "class-outside-alloc-not-apple");
  }
  std::vector<uint64_t> classes(classSet.begin(), classSet.end());
  std::map<uint64_t, std::vector<std::pair<uint64_t, uint64_t>>> classGlobals;
  if (!classes.empty()) {
    std::unordered_map<uint64_t, uint64_t> ptrTarget;
    ptrTarget.reserve(metaPtrs.size());
    for (const auto &p : metaPtrs)
      ptrTarget[p.address] = p.target;
    std::unordered_set<uint64_t> appleSet;
    for (const auto &[_, vals] : origTable.ordered)
      for (uint64_t v : vals)
        appleSet.insert(add(base, v));
    for (uint64_t addr : classes) {
      auto sit = ptrTarget.find(addr + 8);
      require(sit != ptrTarget.end(), "class-missing-superclass-reloc");
      uint64_t sup = sit->second;
      if (!classSet.count(sup) && !appleSet.count(sup))
        require(refs.isImageBacked(sup), "class-superclass-not-image-backed");
      ClassLayout cl = readClassLayout(candidate, ptrTarget.at(addr + 64));
      std::vector<uint64_t> offsets;
      if (cl.fieldOffset) {
        offsets.reserve(cl.fields);
        for (uint32_t i = 0; i < cl.fields; ++i) {
          uint64_t w;
          std::memcpy(&w, metaData.data() + (addr - allocAddr) + 8ull * (cl.fieldOffset + i), 8);
          offsets.push_back(w);
        }
      }
      auto writes = fieldOffsetWrites(candidate, refs, cl, offsets);
      if (!writes.empty()) {
        out.classGlobals += writes.size();
        classGlobals[addr] = std::move(writes);
      }
    }
  }
  out.classRecords = classes.size();

  // 3. Emit the 4 pointer tables via swift-table-writer and register in dyld Swift opt header.
  fs::path scratch(scratchDir);
  std::string metaTable = emitSwiftTable(entries, helpers.tableWriterPath, scratch / "metadata", keepArtifacts);
  if (!metaData.empty())
    out.blobs.push_back({"swift_metadata", allocAddr, std::move(metaData)});
  uint64_t metaTableAddr = layout.slots.at("swift_table").address;
  out.blobs.push_back({"swift_table", metaTableAddr, std::move(metaTable)});

  std::vector<std::pair<std::string, const EntryMap *>> auxKinds = {{"witness", &witnessEntries}};
  if (!metatypeEntries.empty())
    auxKinds.emplace_back("metatype", &metatypeEntries);
  if (!normalizedEntries.empty())
    auxKinds.emplace_back("normalized", &normalizedEntries);
  size_t slot = roots.pointerTables.size();
  require(slot + auxKinds.size() <= 8, "dyld-swift-slots-full");

  for (size_t i = 0; i < auxKinds.size(); ++i) {
    const auto &[kind, mapPtr] = auxKinds[i];
    std::string blob = emitSwiftTable(*mapPtr, helpers.tableWriterPath, scratch / kind, keepArtifacts);
    std::string resName = "swift_" + kind + "_table";
    uint64_t addr = layout.slots.at(resName).address;
    uint64_t regAddr = roots.headerAddr + 40 + 8 * (slot + i);
    require(candidate.read(regAddr, 8).u64(0) == 0, "dyld-swift-slot-occupied", kind);
    out.blobs.push_back({resName, addr, std::move(blob)});
    uint64_t rel = addr - base;
    std::string after(8, '\0');
    std::memcpy(after.data(), &rel, 8);
    out.byteEdits.push_back({regAddr, std::string(8, '\0'), std::move(after), "swift-table-reg-" + kind});
  }

  // Empty guest-record region (64 bytes).
  std::string guestRegion;
  if (layout.slots.count("swift_guest_records")) {
    guestRegion = buildEmptyGuestRegion();
    require(guestRegion.size() <= layout.slots.at("swift_guest_records").reserve, "guest-region-exceeds-reserve");
    out.blobs.push_back({"swift_guest_records", layout.slots.at("swift_guest_records").address, guestRegion});
  }

  // 4. Witness runtime link & relocate (witness_runtime.py:recipe).
  RuntimeProfile prof = readRuntimeProfile(candidate, helpers);
  uint64_t codeAddr = layout.slots.at("swift_runtime_code").address;
  uint64_t dataAddr = layout.slots.at("swift_runtime_data").address;
  auto [rtCode, rtSyms] = emitWitnessTemplate(helpers.witnessTemplatePath, helpers.witnessTemplateSha256,
                                              helpers.runtimeObjPath, helpers.runtimeObjSha256, codeAddr, dataAddr);

  struct RedirectSpec {
    std::string name;
    uint64_t entry, table;
  };
  std::vector<RedirectSpec> families;
  families.push_back({"witness", prof.entry, layout.slots.at("swift_witness_table").address});
  if (presentKinds.count("metatype"))
    families.push_back({"metatype", prof.metatypeEntry, layout.slots.at("swift_metatype_table").address});
  if (presentKinds.count("objc-class-wrapper"))
    families.push_back({"objc_wrapper", prof.objcWrapperEntry, layout.slots.at("swift_metatype_table").address});
  if (presentKinds.count("existential"))
    families.push_back({"existential", prof.existentialEntry, layout.slots.at("swift_metatype_table").address});
  if (presentKinds.count("tuple")) {
    require(prof.tupleEntryPrefix == 112, "tuple-entry-prefix-differs");
    families.push_back({"tuple", prof.tupleEntry, layout.slots.at("swift_metatype_table").address});
  }
  if (presentKinds.count("function"))
    for (const auto &[fnName, fnAddr] : prof.functionEntries)
      families.push_back({fnName, fnAddr, layout.slots.at("swift_metatype_table").address});
  if (!metadataShapes.empty() || !classes.empty() || !packs.empty()) {
    require(packs.empty() || rtSyms.count("_hao_metadata_packs"), "runtime-missing-packs");
    require(classes.empty() || rtSyms.count("_hao_class_registration"), "runtime-missing-class-reg");
    families.push_back({"metadata", prof.metadataLookup,
                        metadataShapes.empty() ? 0 : layout.slots.at("swift_normalized_table").address});
  }

  auto classFns = [&]() -> std::array<uint64_t, 4> {
    auto objc = cachedSymbols(candidate, "/usr/lib/libobjc.A.dylib");
    auto pth = cachedSymbols(candidate, "/usr/lib/system/libsystem_pthread.dylib");
    auto dyld = cachedSymbols(candidate, "/usr/lib/system/libdyld.dylib");
    return {objc.at("_objc_readClassPair"), pth.at("_sched_yield"), pth.at("_pthread_self"),
            dyld.at("_dyld_image_header_containing_address")};
  };

  std::set<std::string> funcNames;
  for (const auto &[fn, _] : kFunctionEntries)
    funcNames.insert(fn);

  fs::path rtDir = scratch / "runtime";
  fs::create_directories(rtDir);
  uint64_t shapeAddr = dataAddr + 4096;
  uint64_t dataSize = 0;
  std::vector<assemble::NewPointer> rtPtrs;
  std::vector<std::pair<uint64_t, std::string>> scalarFields;
  constexpr uint64_t kRuntimeBaseBias = 4096;

  for (const auto &fam : families) {
    worker::running();
    uint64_t wrapper = rtSyms.at("_hao_" + fam.name + "_lookup");
    uint64_t config = rtSyms.at("_hao_" + fam.name + "_runtime");
    size_t pad = (16 - (rtCode.size() % 16)) % 16;
    rtCode.append(pad, '\0');
    uint64_t tramp = codeAddr + rtCode.size();
    Span srcSpan = candidate.read(fam.entry, 256);
    std::string srcBytes(reinterpret_cast<const char *>(srcSpan.data), 256);
    fs::path srcPath = rtDir / (fam.name + "-entry.bin");
    worker::writeNew(srcPath.string(), srcBytes);
    auto runReloc = [&](uint64_t slide, const std::string &suf) -> std::pair<std::string, std::string> {
      fs::path pPath = rtDir / (fam.name + "-entry-patch" + suf + ".bin");
      fs::path fPath = rtDir / (fam.name + "-fallback" + suf + ".bin");
      auto proc = worker::runProcess({helpers.relocatePath, srcPath.string(), hexAddr(fam.entry + slide),
                                      hexAddr(wrapper + slide), hexAddr(tramp + slide), pPath.string(), fPath.string()});
      require(proc.code == 0, "relocate-failed", proc.err);
      std::string p = cache::readFile(pPath.string(), 1 << 20), f = cache::readFile(fPath.string(), 1 << 20);
      if (!keepArtifacts) {
        fs::remove(pPath);
        fs::remove(fPath);
      }
      return {std::move(p), std::move(f)};
    };
    auto [patch, fallback] = runReloc(0, "");
    auto [sPatch, sFallback] = runReloc(0x100000, "-slid");
    if (!keepArtifacts)
      fs::remove(srcPath);
    require(patch == sPatch && fallback == sFallback, "relocated-entry-not-pic", fam.name);
    rtCode.append(fallback);

    std::vector<uint64_t> fields;
    if (funcNames.count(fam.name)) {
      fields = {fam.table, prof.lookup, prof.functionEntries[0].second, prof.base + kRuntimeBaseBias, tramp,
                prof.neverDescriptor, prof.errorProtocol};
    } else if (fam.name == "tuple") {
      fields = {fam.table, prof.lookup, fam.entry, prof.base + kRuntimeBaseBias, tramp};
    } else if (fam.name == "objc_wrapper" || fam.name == "existential") {
      fields = {fam.table, prof.lookup, fam.entry, tramp};
    } else if (fam.name == "metadata") {
      fields = {prof.mode, fam.table, prof.lookup, tramp, shapeAddr};
      uint64_t nShapes = metadataShapes.size();
      scalarFields.emplace_back(config - dataAddr + 40, std::string(reinterpret_cast<const char *>(&nShapes), 8));
      if (!classes.empty()) {
        auto tl = computeClassTable(shapeAddr + 16 * metadataShapes.size(), classes.size(), out.classGlobals);
        auto cf = classFns();
        fields.insert(fields.end(),
                      {0, tl.classes, 0, tl.states, tl.owners, cf[0], cf[1], cf[2], cf[3], tl.imageInfo,
                       tl.globalStarts, tl.globalPairs});
        uint64_t nCls = classes.size();
        scalarFields.emplace_back(config - dataAddr + 56, std::string(reinterpret_cast<const char *>(&nCls), 8));
      }
      if (!packs.empty()) {
        while (fields.size() < 17)
          fields.push_back(0);
        uint64_t after = shapeAddr + 16 * metadataShapes.size();
        uint64_t packAddr =
            classes.empty() ? after : computeClassTable(after, classes.size(), out.classGlobals).end;
        fields.push_back(packAddr);
        uint64_t nPacks = packs.size();
        scalarFields.emplace_back(config - dataAddr + 144, std::string(reinterpret_cast<const char *>(&nPacks), 8));
      }
    } else {
      fields = {prof.once, prof.initialize, prof.mode, fam.table, prof.lookup};
      if (fam.name == "metatype")
        fields.push_back(fam.entry);
      fields.push_back(tramp);
    }
    require(config >= dataAddr, "runtime-config-below-data");
    dataSize = std::max<uint64_t>(dataSize, config - dataAddr + fields.size() * 8);
    for (size_t i = 0; i < fields.size(); ++i)
      if (fields[i])
        rtPtrs.push_back({config + 8 * i, fields[i]});
    out.byteEdits.push_back({fam.entry, srcBytes.substr(0, patch.size()), std::move(patch), "swift-redirect-" + fam.name});
  }

  uint64_t extAddr = rtSyms.at("_hao_swmd_extension");
  require(extAddr >= dataAddr && extAddr + 48 <= dataAddr + 4096, "guest-provider-oob");
  dataSize = std::max<uint64_t>(dataSize, extAddr + 48 - dataAddr);
  uint64_t regOff = (!guestRegion.empty() && layout.slots.count("swift_guest_records"))
                        ? (layout.slots.at("swift_guest_records").address - prof.base)
                        : 0;
  uint64_t regSz = regOff ? guestRegion.size() : 0;
  scalarFields.emplace_back(extAddr - dataAddr, buildProviderHeader(regOff, regSz));
  out.guestProviderOffset = extAddr - prof.base;
  out.guestRegionOffset = regOff;
  out.guestRegionSize = regSz;

  if (!metadataShapes.empty() || !classes.empty() || !packs.empty()) {
    require(dataSize <= 4096, "runtime-config-overlaps-shapes");
    size_t idx = 0;
    for (const auto &[descOff, shape] : metadataShapes) {
      uint64_t a = shapeAddr + 16 * idx++;
      rtPtrs.push_back({a, add(prof.base, descOff)});
      uint32_t pair[2] = {shape.first, shape.second};
      scalarFields.emplace_back(a - dataAddr + 8, std::string(reinterpret_cast<const char *>(pair), 8));
    }
    dataSize = 4096 + metadataShapes.size() * 16;
  }
  if (!classes.empty()) {
    auto tl = computeClassTable(shapeAddr + 16 * metadataShapes.size(), classes.size(), out.classGlobals);
    for (size_t i = 0; i < classes.size(); ++i)
      rtPtrs.push_back({tl.classes + 8 * i, classes[i]});
    scalarFields.emplace_back(tl.imageInfo - dataAddr, std::string(8, '\0'));
    if (out.classGlobals) {
      std::string startsBuf;
      startsBuf.reserve(4 * (classes.size() + 1));
      uint32_t pairIdx = 0;
      for (uint64_t a : classes) {
        appendPOD(startsBuf, pairIdx);
        if (auto it = classGlobals.find(a); it != classGlobals.end()) {
          for (auto [gAddr, val] : it->second) {
            rtPtrs.push_back({tl.globalPairs + 16ull * pairIdx, gAddr});
            scalarFields.emplace_back(tl.globalPairs + 16ull * pairIdx + 8 - dataAddr,
                                      std::string(reinterpret_cast<const char *>(&val), 8));
            ++pairIdx;
          }
        }
      }
      appendPOD(startsBuf, pairIdx);
      scalarFields.emplace_back(tl.globalStarts - dataAddr, std::move(startsBuf));
    }
    dataSize = tl.end - dataAddr;
  }
  if (!packs.empty()) {
    uint64_t after = shapeAddr + 16 * metadataShapes.size();
    uint64_t packAddr = classes.empty() ? after : computeClassTable(after, classes.size(), out.classGlobals).end;
    for (size_t i = 0; i < packs.size(); ++i)
      rtPtrs.push_back({packAddr + 8 * i, packs[i]});
    dataSize = packAddr + 8 * packs.size() - dataAddr;
  }

  require(rtCode.size() <= layout.slots.at("swift_runtime_code").reserve &&
              dataSize <= layout.slots.at("swift_runtime_data").reserve,
          "swift-runtime-exceeds-reserve");
  std::string rtData(dataSize, '\0');
  for (const auto &[off, bytes] : scalarFields)
    std::memcpy(rtData.data() + off, bytes.data(), bytes.size());

  out.blobs.push_back({"swift_runtime_code", codeAddr, std::move(rtCode)});
  out.blobs.push_back({"swift_runtime_data", dataAddr, std::move(rtData)});
  for (const auto &b : out.blobs)
    require(b.data.size() <= layout.slots.at(b.reservation).reserve, "swift-alloc-too-small", b.reservation);

  out.newPointerFields = std::move(metaPtrs);
  out.newPointerFields.insert(out.newPointerFields.end(), rtPtrs.begin(), rtPtrs.end());

  out.pointerEdits.push_back({roots.swiftPointer, roots.table, metaTableAddr, true, true});
  uint64_t oldRel = roots.table - base, newRel = metaTableAddr - base;
  std::string bef(8, '\0'), aft(8, '\0');
  std::memcpy(bef.data(), &oldRel, 8);
  std::memcpy(aft.data(), &newRel, 8);
  out.byteEdits.insert(out.byteEdits.begin(), {roots.dyldOffset, std::move(bef), std::move(aft), "swift-dyld-root"});

  out.totalKeys = entries.size();
  for (const auto &mr : matRecords) {
    if (mr.isWitness)
      ++out.witnessesCount;
    else if (!isConstructorKind(mr.rk) && mr.rk != "metadata-pack" && mr.rk != "witness-pack")
      ++out.recordsCount;
  }
  return out;
}

} // namespace metadata
