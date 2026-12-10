#include "provider_objc.h"
#include "../core/macho.h"
#include "../core/operation.h"
#include "../core/slide.h"
#include "../prepare/baselines.h"
#include "../prepare/graph.h"
#include "../worker.h"
#include "hao_worker.h"
#include <algorithm>
#include <array>
#include <cstring>
#include <filesystem>
#include <map>
#include <set>
#include <unordered_map>
#include <unordered_set>

namespace metadata {

namespace fs = std::filesystem;
using cache::add;
using cache::Family;
using cache::Span;

namespace {

void require(bool ok, const char *reason, const std::string &detail = {}) {
  if (!ok)
    cache::refuse(reason, detail);
}

uint64_t alignPage(uint64_t v) { return (v + 4095ull) & ~4095ull; }

uint64_t parseHexU64(const std::string &s) {
  size_t pos = 0;
  unsigned long long v = std::stoull(s, &pos, 0);
  require(pos == s.size(), "bad-hex-u64", s);
  return uint64_t(v);
}

uint64_t relAddr(uint64_t base, int64_t delta) {
  return delta >= 0 ? add(base, uint64_t(delta)) : (base - uint64_t(-delta));
}

template <class T> std::string packLE(const T &v) {
  std::string s(sizeof(T), '\0');
  std::memcpy(s.data(), &v, sizeof(T));
  return s;
}

std::string diskString(const cache::DiskReader &r, uint64_t addr) {
  require(addr != 0, "objc-null-disk-string");
  std::string out;
  for (size_t i = 0; i < 65536; ++i) {
    uint8_t b = r.read(addr + i, 1).u8(0);
    if (b == 0)
      return out;
    out.push_back(char(b));
  }
  cache::refuse("objc-disk-string-limit");
}

// Slide-aware family reader matching objc_emit.py:FamilyReader (exact slide-chain membership check).
class FamilyReader {
public:
  const Family &family;
  std::vector<cache::FamilySlide> slides;
  struct SlideRange {
    uint64_t lo, hi;
    size_t idx;
  };
  std::vector<SlideRange> slideRanges;

  explicit FamilyReader(const Family &f) : family(f), slides(cache::familySlides(f)) {
    for (size_t i = 0; i < slides.size(); ++i) {
      const auto &m = f.files[slides[i].file]->mappings[slides[i].mapping];
      slideRanges.push_back({m.address, add(m.address, m.size), i});
    }
    std::sort(slideRanges.begin(), slideRanges.end(),
              [](const SlideRange &a, const SlideRange &b) { return a.lo < b.lo; });
  }

  std::pair<uint64_t, bool> ptrAndMember(uint64_t addr) const {
    auto it = std::upper_bound(slideRanges.begin(), slideRanges.end(), addr,
                               [](uint64_t a, const SlideRange &r) { return a < r.lo; });
    if (it != slideRanges.begin()) {
      --it;
      if (addr + 8 <= it->hi) {
        const auto &info = slides[it->idx].info;
        uint64_t off = addr - it->lo;
        std::optional<uint64_t> found;
        info.page(uint32_t(off / 4096), [&](uint64_t mOff, uint64_t raw) {
          if (mOff == off)
            found = info.decode(raw);
        });
        if (found)
          return {*found, true};
      }
    }
    return {family.read(addr, 8).u64(0), false};
  }

  uint64_t ptr(uint64_t addr) const { return ptrAndMember(addr).first; }
  std::string str(uint64_t addr) const { return std::string(family.cstringAt(addr, 65536)); }

  struct ListItem {
    uint64_t address;
    std::optional<uint16_t> imageIndex;
  };
  std::vector<ListItem> lists(uint64_t val) const {
    if (!val)
      return {};
    if ((val & 1u) == 0)
      return {{val, std::nullopt}};
    uint64_t addr = val & ~1ull;
    Span h = family.read(addr, 8);
    uint32_t stride = h.u32(0), cnt = h.u32(4);
    require(stride == 8 && cnt > 0 && cnt <= 65535, "invalid-relative-list-list");
    std::vector<ListItem> out;
    std::set<uint64_t> seen;
    for (uint32_t i = 0; i < cnt; ++i) {
      uint64_t field = addr + 8 + 8ull * i;
      uint64_t raw = family.read(field, 8).u64(0);
      int64_t delta = int64_t(raw >> 16);
      if (delta & (1ll << 47))
        delta -= (1ll << 48);
      uint64_t tgt = relAddr(field, delta);
      family.read(tgt, 8);
      require(seen.insert(tgt).second, "dup-relative-list-attachment");
      out.push_back({tgt, uint16_t(raw & 65535u)});
    }
    return out;
  }
};

// ---- Provider ObjC Inventory (objc_emit.py:provider_inventory) -----------------------------------------------

struct IvarInfo {
  std::string name;
  uint32_t offset = 0, alignment = 0;
  uint64_t offsetStorage = 0; // source address
};

struct ClassRow {
  std::string image, name;
  uint64_t sourceAddress = 0, address = 0, sourceRo = 0, ro = 0, metaclass = 0;
  uint32_t dataFlags = 0, instanceStart = 0, instanceSize = 0;
  std::vector<IvarInfo> ivars;
};

struct MethodRow {
  std::string selector, types;
  uint64_t typesAddress = 0, imp = 0;
};

struct MethodListRow {
  std::string image;
  uint64_t sourceAddress = 0, address = 0;
  uint32_t flags = 0, count = 0;
  bool small = false;
  std::vector<MethodRow> methods;
};

struct ProtocolRow {
  std::string image, name;
  uint64_t address = 0;
  uint32_t size = 0, flags = 0;
};

struct CategoryListRef {
  std::string kind;
  uint64_t address = 0;
};

struct CategoryRow {
  std::string image, name;
  uint64_t address = 0;
  std::string classBindSymbol;
  std::vector<CategoryListRef> lists;
};

struct SelectorRefRow {
  uint64_t address = 0;
  std::string selector;
};

struct ImageInfoRow {
  std::string path;
  bool hasInfo = false;
  uint64_t infoAddress = 0;
  uint32_t sourceFlags = 0;
};

struct ProviderInventory {
  std::vector<ImageInfoRow> images;
  std::vector<ClassRow> classes;
  std::vector<ProtocolRow> protocols;
  std::vector<CategoryRow> categories;
  std::vector<MethodListRow> methodLists;
  std::vector<SelectorRefRow> selectorRefs;
  std::set<std::string> selectors;
  std::set<std::string> smallMethodTypes;
};

struct KindSpec {
  const char *name;
  uint64_t catOffset;
  bool isMeta;
  uint64_t roOffset;
};
constexpr std::array<KindSpec, 5> kKinds = {{
    {"instanceMethods", 16, false, 32},
    {"classMethods", 24, true, 32},
    {"protocols", 32, false, 40},
    {"instanceProperties", 40, false, 64},
    {"classProperties", 48, true, 64},
}};

ProviderInventory scanProviderInventory(const json::Value &plan,
                                        const std::vector<const cache::Provider *> &providers) {
  ProviderInventory inv;
  std::map<std::pair<std::string, uint64_t>, size_t> methodListIdx;
  auto addMethods = [&](const cache::DiskReader &r, uint64_t val, const std::string &path, int64_t slide) {
    if (!val)
      return;
    std::vector<uint64_t> targets;
    if ((val & 1u) == 0) {
      targets.push_back(val);
    } else {
      uint64_t addr = val & ~1ull;
      Span h = r.read(addr, 8);
      uint32_t stride = h.u32(0), cnt = h.u32(4);
      require(stride == 8 && cnt > 0 && cnt <= 65535, "disk-relative-list-list");
      for (uint32_t i = 0; i < cnt; ++i) {
        uint64_t field = addr + 8 + 8ull * i;
        uint64_t raw = r.number(field);
        int64_t delta = int64_t(raw >> 16);
        if (delta & (1ll << 47))
          delta -= (1ll << 48);
        targets.push_back(relAddr(field, delta));
      }
    }
    for (uint64_t target : targets) {
      if (methodListIdx.count({path, target}))
        continue;
      Span hdr = r.read(target, 8);
      uint32_t flags = hdr.u32(0), count = hdr.u32(4);
      bool small = (flags & 0x80000000u) != 0;
      uint32_t stride = flags & 0xfffcu;
      require(count <= 100000 && stride == (small ? 12u : 24u), "provider-method-list-layout");
      require((flags & ~0xe000ffffu) == 0 && !(flags & 0x20000000u) && (!(flags & 0x40000000u) || small),
              "provider-method-list-flags");
      MethodListRow ml{path, target, uint64_t(int64_t(target) + slide), flags, count, small, {}};
      ml.methods.reserve(count);
      for (uint32_t i = 0; i < count; ++i) {
        uint64_t entry = target + 8 + uint64_t(i) * stride;
        uint64_t selAddr, typAddr, impAddr;
        if (small) {
          Span e = r.read(entry, 12);
          selAddr = r.ptr(relAddr(entry, e.i32(0)));
          typAddr = relAddr(entry + 4, e.i32(4));
          impAddr = relAddr(entry + 8, e.i32(8));
        } else {
          selAddr = r.ptr(entry);
          typAddr = r.ptr(entry + 8);
          impAddr = r.ptr(entry + 16);
        }
        std::string sel = diskString(r, selAddr), typ = diskString(r, typAddr);
        inv.selectors.insert(sel);
        if (small)
          inv.smallMethodTypes.insert(typ);
        ml.methods.push_back({std::move(sel), std::move(typ), uint64_t(int64_t(typAddr) + slide),
                              impAddr ? uint64_t(int64_t(impAddr) + slide) : 0});
      }
      methodListIdx[{path, target}] = inv.methodLists.size();
      inv.methodLists.push_back(std::move(ml));
    }
  };

  const auto &planProvs = plan.at("providers").list();
  require(planProvs.size() == providers.size(), "provider-count-mismatch");
  for (size_t pi = 0; pi < planProvs.size(); ++pi) {
    const auto &pJson = planProvs[pi];
    const cache::Provider &prov = *providers[pi];
    const cache::DiskReader &r = prov.reader;
    const std::string &path = pJson.at("path").str();
    int64_t slide = pJson.at("placement").at("uniform_slide").i64();
    ImageInfoRow imgRow{path, false, 0, 0};

    for (const auto &sec : prov.sections) {
      if (sec.name == "__objc_imageinfo") {
        require(sec.size == 8, "provider-imageinfo-size");
        imgRow.hasInfo = true;
        imgRow.infoAddress = uint64_t(int64_t(sec.address) + slide);
        imgRow.sourceFlags = r.read(sec.address + 4, 4).u32(0);
      } else if (sec.name == "__objc_classlist") {
        require((sec.size % 8) == 0, "provider-classlist-align");
        for (uint64_t off = 0; off < sec.size; off += 8) {
          uint64_t cls = r.ptr(sec.address + off);
          uint64_t roBits = r.ptr(cls + 32), ro = roBits & ~7ull, isa = r.ptr(cls);
          Span roHdr = r.read(ro, 16);
          require(roHdr.u32(12) == 0, "class-ro-reserved");
          ClassRow cr{path,
                      diskString(r, r.ptr(ro + 24)),
                      cls,
                      uint64_t(int64_t(cls) + slide),
                      ro,
                      uint64_t(int64_t(ro) + slide),
                      uint64_t(int64_t(isa) + slide),
                      uint32_t(roBits & 7u),
                      roHdr.u32(4),
                      roHdr.u32(8),
                      {}};
          uint64_t ivars = r.ptr(ro + 48);
          if (ivars) {
            Span ih = r.read(ivars, 8);
            require(ih.u32(0) == 32 && ih.u32(4) <= 100000, "provider-ivar-list");
            for (uint32_t i = 0; i < ih.u32(4); ++i) {
              uint64_t f = ivars + 8 + 32ull * i;
              uint64_t offStor = r.ptr(f);
              cr.ivars.push_back({diskString(r, r.ptr(f + 8)), r.read(offStor, 4).u32(0), r.read(f + 24, 4).u32(0),
                                  offStor});
            }
          }
          inv.classes.push_back(std::move(cr));
          for (uint64_t obj : {cls, isa}) {
            uint64_t dro = r.ptr(obj + 32) & ~7ull;
            addMethods(r, r.ptr(dro + 32), path, slide);
          }
        }
      } else if (sec.name == "__objc_protolist") {
        require((sec.size % 8) == 0, "provider-protolist-align");
        for (uint64_t off = 0; off < sec.size; off += 8) {
          uint64_t proto = r.ptr(sec.address + off);
          uint32_t psz = r.read(proto + 64, 4).u32(0), pflags = r.read(proto + 68, 4).u32(0);
          require(psz == 72 || psz == 80 || psz == 88 || psz == 96, "provider-proto-size");
          inv.protocols.push_back({path, diskString(r, r.ptr(proto + 8)), uint64_t(int64_t(proto) + slide), psz, pflags});
          for (uint64_t mOff : {24ull, 32ull, 40ull, 48ull})
            addMethods(r, r.ptr(proto + mOff), path, slide);
        }
      } else if (sec.name == "__objc_catlist" || sec.name == "__objc_nlcatlist") {
        require((sec.size % 8) == 0, "provider-catlist-align");
        for (uint64_t off = 0; off < sec.size; off += 8) {
          uint64_t cat = r.ptr(sec.address + off);
          CategoryRow cr{path, diskString(r, r.ptr(cat)), uint64_t(int64_t(cat) + slide), {}, {}};
          if (auto bit = r.binds.find(cat + 8); bit != r.binds.end())
            cr.classBindSymbol = bit->second.symbol;
          for (const auto &ks : kKinds) {
            uint64_t val = r.ptr(cat + ks.catOffset);
            if (val)
              cr.lists.push_back({ks.name, uint64_t(int64_t(val) + slide)});
            if (std::string_view(ks.name).find("Methods") != std::string_view::npos)
              addMethods(r, val, path, slide);
          }
          inv.categories.push_back(std::move(cr));
        }
      } else if (sec.name == "__objc_selrefs") {
        require((sec.size % 8) == 0, "provider-selrefs-align");
        for (uint64_t off = 0; off < sec.size; off += 8) {
          std::string sel = diskString(r, r.ptr(sec.address + off));
          inv.selectors.insert(sel);
          inv.selectorRefs.push_back({uint64_t(int64_t(sec.address + off) + slide), std::move(sel)});
        }
      }
    }
    inv.images.push_back(std::move(imgRow));
  }
  return inv;
}

// ---- Metadata slot allocation (run_metadata.py:allocate_metadata) --------------------------------------------

struct SourceObjCInfo {
  uint64_t selectorBase = 0, legacyObjcRoot = 0;
  uint64_t tableSizes[3] = {};
  std::unordered_map<std::string, uint64_t> canonicalNames[3]; // selector, class, protocol
  std::unordered_map<std::string, uint64_t> protocolObjects;
  std::vector<std::string> origObjcOrder;
};

SourceObjCInfo readSourceObjCInfo(const Family &source) {
  SourceObjCInfo out;
  Span main = source.main().bytes();
  uint64_t optsAddr = add(source.base, main.u64(464)), optsSize = main.u64(472);
  require(optsSize == 72 || optsSize == 136, "objc-opt-header-extent");
  Span raw = source.read(optsAddr, 72);
  out.selectorBase = add(source.base, raw.u64(48));

  // Header info order for category_edits.
  uint64_t roAddr = add(source.base, raw.u64(8));
  Span roHead = source.read(roAddr, 8);
  uint32_t cnt = roHead.u32(0), stride = roHead.u32(4);
  require(cnt > 0 && cnt < 65536 && (stride == 16 || stride == 24), "objc-header-info-array");
  out.origObjcOrder.reserve(cnt);
  for (uint32_t i = 0; i < cnt; ++i) {
    uint64_t field = roAddr + 8 + uint64_t(i) * stride;
    uint64_t mh = relAddr(field, source.read(field, 8).i64(0));
    auto idx = source.imageAt(mh);
    require(idx.has_value(), "objc-header-img-missing");
    out.origObjcOrder.push_back(source.images[*idx].path);
  }

  // Legacy root in libobjc.
  auto libIt = std::find_if(source.images.begin(), source.images.end(),
                            [](const cache::ImageEntry &e) { return e.path == "/usr/lib/libobjc.A.dylib"; });
  require(libIt != source.images.end(), "libobjc-missing");
  for (const auto &sec : cache::sectionsOf(cache::cachedCommands(source, libIt->address)))
    if (sec.segment == "__TEXT" && sec.name == "__objc_opt_ro") {
      require(out.legacyObjcRoot == 0, "legacy-objc-root-ambig");
      out.legacyObjcRoot = sec.address;
    }
  require(out.legacyObjcRoot != 0, "legacy-objc-root-missing");

  FamilyReader reader(source);
  const size_t fieldOff[3] = {24, 32, 40}; // selector, class, protocol
  for (int k = 0; k < 3; ++k) {
    auto tbl = prepare::readObjcTable(source, add(source.base, raw.u64(fieldOff[k])), k == 0);
    out.tableSizes[k] = tbl.data.size;
    out.canonicalNames[k].reserve(tbl.entries.size() * 2);
    for (const auto &e : tbl.entries) {
      std::string name(e.name);
      out.canonicalNames[k].emplace(name, e.address);
      if (k == 2) {
        std::vector<uint64_t> cands;
        for (uint32_t o = 0; o < e.objectCount; ++o) {
          uint64_t a = tbl.objects[e.firstObject + o].first;
          if ((source.read(a + 68, 4).u32(0) & (1u << 29)) &&
              std::find(cands.begin(), cands.end(), a) == cands.end())
            cands.push_back(a);
        }
        require(cands.size() == 1, "canonical-protocol-flag", name);
        require(reader.str(reader.ptr(cands[0] + 8)) == name, "canonical-protocol-name", name);
        out.protocolObjects.emplace(std::move(name), cands[0]);
      }
    }
  }
  return out;
}

struct MissingNames {
  std::vector<std::string> selectors, classes, protocols;
};

std::pair<json::Value, MissingNames> allocateMetadataDoc(const json::Value &plan, const SourceObjCInfo &srcInfo,
                                                         const ProviderInventory &inv, const json::Value &transfer,
                                                         uint64_t programPoolSize, uint64_t cachedSize,
                                                         uint64_t patchSize, uint64_t atlasSize,
                                                         const std::optional<SwiftSizing> &swift) {
  MissingNames missing;
  for (const auto &s : inv.selectors)
    if (!srcInfo.canonicalNames[0].count(s))
      missing.selectors.push_back(s);
  std::set<std::string> reqClasses, reqProtos;
  for (const auto &c : inv.classes)
    reqClasses.insert(c.name);
  for (const auto &p : inv.protocols)
    reqProtos.insert(p.name);
  for (const auto &c : reqClasses)
    if (!srcInfo.canonicalNames[1].count(c))
      missing.classes.push_back(c);
  for (const auto &p : reqProtos)
    if (!srcInfo.canonicalNames[2].count(p))
      missing.protocols.push_back(p);
  require(missing.protocols.size() == 1, "checked-emitter-needs-one-new-protocol");

  const auto &images = plan.at("final_image_paths").list();
  size_t count = images.size();
  uint64_t pathBytes = 0;
  for (const auto &p : images)
    pathBytes += p.str().size() + 1;
  uint64_t hdrSz = plan.find("cache_header_size") ? plan.at("cache_header_size").u64() : 552;
  uint64_t prefix = alignPage(hdrSz + 3 * (32 + 56) + count * 64 + pathBytes);

  uint64_t methods = 0;
  for (const auto &ml : inv.methodLists)
    methods += ml.methods.size();
  uint64_t classCnt = inv.classes.size();
  uint64_t cats = inv.categories.size() + transfer.at("incoming").list().size();
  uint64_t provImportRecs = 0;
  for (const auto &p : plan.at("providers").list()) {
    const auto &imp = p.at("import_inventory");
    if (auto *r = imp.find("records"); r && r->isInteger())
      provImportRecs += r->u64();
  }
  uint64_t classPlansCnt = transfer.find("class_plans") ? transfer.at("class_plans").list().size() : 0;

  // Preserve exact run_metadata.py slot_sizes insertion order!
  std::vector<std::pair<std::string, uint64_t>> slotList;
  auto setSlot = [&](const std::string &k, uint64_t v) {
    for (auto &[ek, ev] : slotList)
      if (ek == k) {
        ev = v;
        return;
      }
    slotList.emplace_back(k, v);
  };
  setSlot("rw", alignPage(count * 8 + 4096));
  setSlot("new_protocol", 4096);
  setSlot("provider_rw", alignPage(std::max<uint64_t>(4096, classCnt * 1024 + cats * 256)));
  setSlot("selector", alignPage(srcInfo.tableSizes[0] * 2 + missing.selectors.size() * 128 + 4096));
  setSlot("class", alignPage(srcInfo.tableSizes[1] * 2 + classCnt * 128 + 4096));
  setSlot("protocol", alignPage(srcInfo.tableSizes[2] * 2 + inv.protocols.size() * 128 + 4096));
  setSlot("ro", alignPage(count * 32 + 4096));
  setSlot("imageinfo", alignPage(count * 8 + 4096));
  setSlot("category_lists", alignPage(std::max<uint64_t>(65536, methods * 48 + cats * 1024)));
  uint64_t trieEst = 0;
  for (const auto &p : images)
    trieEst += (p.str().size() + 16) * 4;
  setSlot("path_trie", alignPage(std::max<uint64_t>(65536, trieEst)));
  setSlot("patch_table", alignPage(std::max<uint64_t>(65536, patchSize + patchSize / 4 + provImportRecs * 64)));
  setSlot("cached_pbl", alignPage(cachedSize * 2 + plan.at("providers").list().size() * 65536));
  setSlot("program_pbl", alignPage(programPoolSize * 2 + plan.at("providers").list().size() * classPlansCnt * 4096));
  setSlot("program_trie", alignPage(std::max<uint64_t>(65536, programPoolSize / 8)));
  setSlot("atlas", alignPage(std::max<uint64_t>(65536, atlasSize * 2)));

  auto sumStr = [](const auto &vec) {
    uint64_t n = 0;
    for (const auto &s : vec)
      n += s.size() + 1;
    return n;
  };
  uint64_t selNamesBase = alignPage(std::max<uint64_t>(4096, sumStr(missing.selectors)));
  setSlot("selector_names", alignPage(selNamesBase + sumStr(inv.smallMethodTypes)));
  setSlot("class_names", alignPage(std::max<uint64_t>(4096, sumStr(missing.classes))));
  setSlot("protocol_names", alignPage(std::max<uint64_t>(4096, sumStr(missing.protocols))));

  // Preserve exact run_metadata.py insertion order for Swift slots!
  if (swift) {
    const char *swiftOrder[] = {"swift_metadata",      "swift_table",          "swift_witness_table",
                                "swift_runtime_code",  "swift_runtime_data",   "swift_guest_records",
                                "swift_metatype_table", "swift_normalized_table"};
    for (const char *k : swiftOrder)
      if (auto it = swift->sizes.find(k); it != swift->sizes.end())
        setSlot(k, alignPage(std::max<uint64_t>(4096, it->second)));
  }
  uint64_t sumAll = 0;
  for (const auto &[_, v] : slotList)
    sumAll += v;
  setSlot("slide_info", alignPage(4096 + (sumAll / 4096) * 4));

  std::map<std::string, uint64_t> slotMap(slotList.begin(), slotList.end());
  std::vector<std::string> execSlots, rwSlots, roSlots;
  if (slotMap.count("swift_runtime_code"))
    execSlots.push_back("swift_runtime_code");
  rwSlots = {"rw", "new_protocol", "provider_rw"};
  if (slotMap.count("swift_metadata"))
    rwSlots.push_back("swift_metadata");
  if (slotMap.count("swift_runtime_data"))
    rwSlots.push_back("swift_runtime_data");
  std::set<std::string> nonRo(execSlots.begin(), execSlots.end());
  nonRo.insert(rwSlots.begin(), rwSlots.end());
  for (const auto &[k, _] : slotList)
    if (!nonRo.count(k))
      roSlots.push_back(k);

  uint64_t headerSize = prefix;
  for (const auto &k : execSlots)
    prefix += slotMap.at(k);
  uint64_t rwSize = 0, roSize = 0;
  for (const auto &k : rwSlots)
    rwSize += slotMap.at(k);
  for (const auto &k : roSlots)
    roSize += slotMap.at(k);
  uint64_t extent = prefix + rwSize + roSize;

  std::vector<std::pair<uint64_t, uint64_t>> occupied;
  for (const auto &r : plan.at("original_mapping_records").list())
    occupied.push_back({r.at("address").u64(), add(r.at("address").u64(), r.at("size").u64())});
  for (const auto &p : plan.at("providers").list())
    for (const auto &m : p.at("placement").at("mappings").list())
      occupied.push_back({m.at("address").u64(), add(m.at("address").u64(), m.at("size").u64())});
  for (const auto &r : plan.at("preserved_nonfile_reservations").list())
    occupied.push_back({r.at("address").u64(), add(r.at("address").u64(), r.at("size").u64())});
  const auto &firstRec = plan.at("original_mapping_records").list().at(0);
  uint64_t mainEnd = add(firstRec.at("address").u64(), firstRec.at("size").u64());
  occupied.push_back({mainEnd, add(mainEnd, plan.at("base_layout").at("required_main_text_growth").u64())});
  std::sort(occupied.begin(), occupied.end());

  const auto &reg = plan.at("shared_region");
  uint64_t regStart = reg.at("start").u64(), regSize = reg.at("size").u64(), maxSlide = reg.at("max_slide").u64();
  uint64_t cursor = alignPage(regStart);
  if (swift && swift->codeAnchor)
    cursor = std::max(cursor, alignPage(*swift->codeAnchor - (1ull << 31) + 4096));
  for (auto [lo, hi] : occupied) {
    if (cursor + extent <= lo)
      break;
    if (cursor < hi)
      cursor = alignPage(hi);
  }
  require(cursor + extent + maxSlide <= regStart + regSize, "fresh-metadata-exceeds-region");
  if (swift && swift->codeAnchor)
    require(int64_t(cursor + prefix - *swift->codeAnchor) < (1ll << 31), "witness-runtime-exceeds-rel32");

  uint64_t finalSubs = plan.at("main_updates").at("final_cache_file_count").u64();
  char suffix[16];
  std::snprintf(suffix, sizeof suffix, ".%02llu", static_cast<unsigned long long>(finalSubs));
  json::Object doc;
  doc.set("schema", 1);
  doc.set("classification", "current-run measured reservations; content fit and final oracles required");
  doc.set("prefix_size", prefix);
  doc.set("final_images", count);
  doc.set("final_subcaches", finalSubs);
  doc.set("subcache_suffix", suffix);
  doc.set("selector_base", srcInfo.selectorBase);
  doc.set("legacy_objc_root", srcInfo.legacyObjcRoot);
  json::Array maps;
  uint64_t addr = cursor, off = 0;
  const std::pair<uint64_t, uint32_t> mDefs[3] = {{prefix, 5}, {rwSize, 3}, {roSize, 1}};
  for (auto [sz, prot] : mDefs) {
    json::Object m;
    m.set("address", addr);
    m.set("size", sz);
    m.set("file_offset", off);
    m.set("maximum", prot);
    m.set("initial", prot);
    m.set("flags", 0);
    maps.emplace_back(std::move(m));
    addr += sz;
    off += sz;
  }
  doc.set("mappings", std::move(maps));
  auto place = [&](const std::vector<std::string> &grp, uint64_t start) {
    for (const auto &k : grp) {
      json::Object s;
      s.set("address", start);
      s.set("reserve", slotMap.at(k));
      doc.set(k, std::move(s));
      start += slotMap.at(k);
    }
  };
  place(execSlots, cursor + headerSize);
  place(rwSlots, cursor + prefix);
  place(roSlots, cursor + prefix + rwSize);
  return {json::Value(std::move(doc)), std::move(missing)};
}

// ---- Provider ObjC Recipe Builder (objc_emit.py:Recipe + emit_recipe) ----------------------------------------

class RecipeBuilder {
  const FamilyReader &reader;
  const assemble::MetadataLayout &layout;
  std::map<std::string, uint64_t> cursors;
  std::map<uint64_t, assemble::ByteEdit> byteEdits;
  std::map<uint64_t, assemble::PointerEdit> ptrEdits;
  std::vector<assemble::Blob> blobs;
  std::map<uint64_t, uint64_t> newPtrs;

public:
  std::vector<std::pair<uint64_t, std::string>> smallMethodLists;

  RecipeBuilder(const FamilyReader &r, const assemble::MetadataLayout &l) : reader(r), layout(l) {
    for (const auto &[k, s] : l.slots)
      cursors[k] = s.address;
  }

  uint64_t cursor(const std::string &slot) const { return cursors.at(slot); }

  void byte(uint64_t addr, const std::string &data, const std::string &reason) {
    Span befSpan = reader.family.read(addr, data.size());
    std::string before(reinterpret_cast<const char *>(befSpan.data), befSpan.size);
    if (before == data)
      return;
    if (auto it = byteEdits.find(addr); it != byteEdits.end()) {
      require(it->second.after == data, "conflicting-provider-byte-edits");
      return;
    }
    for (const auto &[oldAddr, oldEdit] : byteEdits)
      require(addr + data.size() <= oldAddr || oldAddr + oldEdit.after.size() <= addr, "overlapping-provider-byte-edits");
    if (reason.rfind("canonical direct small methods", 0) == 0)
      smallMethodLists.emplace_back(addr, before);
    byteEdits[addr] = {addr, std::move(before), data, reason};
  }

  void pointer(uint64_t addr, uint64_t target) {
    auto [before, member] = reader.ptrAndMember(addr);
    if (before == target)
      return;
    if (auto it = ptrEdits.find(addr); it != ptrEdits.end()) {
      require(it->second.target == target, "conflicting-provider-ptr-edits");
      return;
    }
    ptrEdits[addr] = {addr, before, target, member, target != 0};
  }

  uint64_t blob(const std::string &slot, const std::string &data, uint64_t align = 8) {
    auto cit = cursors.find(slot);
    require(cit != cursors.end(), "unknown-metadata-slot", slot);
    uint64_t addr = (cit->second + align - 1) & ~(align - 1);
    const auto &s = layout.slots.at(slot);
    require(addr + data.size() <= s.address + s.reserve, "metadata-slot-overflow", slot);
    cit->second = addr + data.size();
    blobs.push_back({slot, addr, data});
    return addr;
  }

  void blobPointer(uint64_t addr, uint64_t target) {
    if (!target)
      return;
    auto [it, ins] = newPtrs.emplace(addr, target);
    if (!ins)
      require(it->second == target, "conflicting-new-ptr-field");
  }

  void finish(MetadataResult &out) {
    for (const auto &[pAddr, _] : ptrEdits)
      for (const auto &[bAddr, bEdit] : byteEdits)
        require(pAddr + 8 <= bAddr || bAddr + bEdit.after.size() <= pAddr, "provider-ptr-byte-overlap");
    out.providerBlobs = std::move(blobs);
    for (auto &[_, e] : byteEdits)
      out.providerByteEdits.push_back(std::move(e));
    for (auto &[_, e] : ptrEdits)
      out.providerPointerEdits.push_back(std::move(e));
    for (auto &[a, t] : newPtrs)
      out.providerNewPointers.push_back({a, t});
    out.smallMethodLists = std::move(smallMethodLists);
  }
};

std::string relativeListBlob(uint64_t address, const std::vector<std::pair<uint64_t, uint16_t>> &entries) {
  require((address % 8) == 0 && !entries.empty() && entries.size() < 65536, "rel-list-blob-geom");
  std::string out(8 + 8 * entries.size(), '\0');
  uint32_t stride = 8, cnt = uint32_t(entries.size());
  std::memcpy(out.data(), &stride, 4);
  std::memcpy(out.data() + 4, &cnt, 4);
  for (size_t i = 0; i < entries.size(); ++i) {
    uint64_t field = address + 8 + 8 * i;
    int64_t delta = int64_t(entries[i].first - field);
    require(delta >= -(1ll << 47) && delta < (1ll << 47), "rel-list-delta-overflow");
    uint64_t word = ((uint64_t(delta) & ((1ull << 48) - 1)) << 16) | entries[i].second;
    std::memcpy(out.data() + 8 + 8 * i, &word, 8);
  }
  return out;
}

} // namespace

MetadataResult prepareMetadata(const Family &source, const Family &candidate, const json::Value &plan,
                               const json::Value &transfer, const std::vector<const cache::Provider *> &providers,
                               uint64_t atlasSize, const std::string &swiftCatalogPath,
                               const std::string &swiftCatalogSha256, const SwiftHelpers &swiftHelpers,
                               const std::string &scratchDir, bool keepArtifacts) {
  MetadataResult res;
  fs::path scratch(scratchDir);
  fs::create_directories(scratch);

  ProviderInventory inv = scanProviderInventory(plan, providers);
  SourceObjCInfo srcInfo = readSourceObjCInfo(source);

  // Final ObjC order on candidate (increasing Mach-O address order).
  std::vector<std::pair<uint64_t, std::string>> objcOrderPairs;
  for (const auto &img : candidate.images) {
    bool seen = false;
    for (const auto &sec : cache::sectionsOf(cache::cachedCommands(candidate, img.address))) {
      if (sec.segment.compare(0, 6, "__DATA") == 0 && sec.name == "__objc_imageinfo") {
        require(!seen && sec.size == 8, "cand-imageinfo-shape", img.path);
        objcOrderPairs.emplace_back(img.address, img.path);
        seen = true;
      }
    }
  }
  std::sort(objcOrderPairs.begin(), objcOrderPairs.end());
  std::map<std::string, uint16_t> finalIndexes;
  for (size_t i = 0; i < objcOrderPairs.size(); ++i)
    finalIndexes[objcOrderPairs[i].second] = uint16_t(i);

  // Source extents for allocate_metadata.
  uint64_t programSize = source.main().bytes().u64(344);
  uint64_t patchSize = source.main().bytes().u64(160);
  uint64_t cachedAddr = source.main().bytes().u64(328);
  uint64_t cachedSize = source.read(add(cachedAddr, 8), 4).u32(0);

  // Optional Swift binary catalog decode + sizing.
  std::optional<Catalog> swiftCat;
  std::optional<SwiftReferences> swiftRefs;
  std::optional<SwiftSizing> swiftSizing;
  if (!swiftCatalogPath.empty()) {
    cache::MappedFile catFile(swiftCatalogPath);
    if (!swiftCatalogSha256.empty())
      require(catFile.sha256() == swiftCatalogSha256, "swift-catalog-sha-differs");
    swiftCat = decodeSwiftCatalog(catFile.bytes());
    swiftRefs.emplace(candidate);
    swiftSizing = computeSwiftSizing(*swiftCat, candidate, *swiftRefs, swiftHelpers, (scratch / "swift-sizing").string());
  }

  auto [layoutDoc, missing] =
      allocateMetadataDoc(plan, srcInfo, inv, transfer, programSize, cachedSize, patchSize, atlasSize, swiftSizing);
  res.layoutDoc = std::move(layoutDoc);
  res.layout = assemble::parseAndValidateLayout(res.layoutDoc, candidate, plan);

  // Swift prepare (if catalog supplied).
  if (swiftCat)
    res.swift = prepareSwift(*swiftCat, candidate, *swiftRefs, res.layout, swiftHelpers, (scratch / "swift").string(),
                             keepArtifacts);

  // Canonical name pools (selector_names + small-method types, class_names, protocol_names).
  std::unordered_map<std::string, uint64_t> selMap = srcInfo.canonicalNames[0],
                                            clsMap = srcInfo.canonicalNames[1],
                                            protoMap = srcInfo.canonicalNames[2],
                                            methodTypesMap;
  auto extendPool = [&](const std::string &slot, const std::vector<std::string> &adds,
                        std::unordered_map<std::string, uint64_t> &dest,
                        const std::set<std::string> *extraTypes = nullptr) {
    const auto &s = res.layout.slots.at(slot);
    std::string pool;
    std::map<std::string, uint64_t> addedHere;
    std::vector<std::string> sortedAdds = adds;
    std::sort(sortedAdds.begin(), sortedAdds.end());
    for (const auto &name : sortedAdds) {
      require(!name.empty() && name.find('\0') == std::string::npos, "bad-missing-name");
      uint64_t a = s.address + pool.size();
      addedHere[name] = a;
      dest[name] = a;
      pool.append(name);
      pool.push_back('\0');
    }
    if (extraTypes) {
      for (const auto &t : *extraTypes) {
        if (auto it = addedHere.find(t); it != addedHere.end()) {
          methodTypesMap[t] = it->second;
        } else {
          uint64_t a = s.address + pool.size();
          methodTypesMap[t] = a;
          pool.append(t);
          pool.push_back('\0');
        }
      }
    }
    require(pool.size() <= s.reserve, "canonical-pool-overflow", slot);
    if (slot == "selector_names") {
      for (const auto &[_, a] : addedHere) {
        int64_t d = int64_t(a - res.layout.selectorBase);
        require(d >= -(1ll << 31) && d < (1ll << 31), "selector-pool-rel-overflow");
      }
      for (const auto &[_, a] : methodTypesMap) {
        int64_t d = int64_t(a - res.layout.selectorBase);
        require(d >= 0 && d < (1ll << 31), "method-types-rel-overflow");
      }
    }
    res.namePoolBlobs.push_back({slot, s.address, std::move(pool)});
    return addedHere;
  };
  auto addedSels = extendPool("selector_names", missing.selectors, selMap, &inv.smallMethodTypes);
  extendPool("class_names", missing.classes, clsMap);
  extendPool("protocol_names", missing.protocols, protoMap);

  auto protoObjs = srcInfo.protocolObjects;
  for (const auto &p : missing.protocols)
    protoObjs[p] = res.layout.slots.at("new_protocol").address;

  // Resolve _OBJC_CLASS_$_Protocol via prepare::Graph.
  prepare::Graph origGraph(source, {});
  json::Value protoClsRes = origGraph.resolve("/usr/lib/libobjc.A.dylib", "_OBJC_CLASS_$_Protocol");
  require(protoClsRes.at("status").str() == "resolved" && protoClsRes.at("kind").str() == "regular",
          "protocol-class-unresolved");
  uint64_t protoCls = 0;
  for (const auto &img : source.images)
    if (img.path == protoClsRes.at("provider").str()) {
      protoCls = add(img.address, parseHexU64(protoClsRes.at("input_offset").str()));
      break;
    }
  require(protoCls != 0, "protocol-class-provider-missing");

  // Emit provider ObjC recipe (objc_emit.py:emit_recipe).
  FamilyReader candReader(candidate), origReader(source);
  RecipeBuilder recipe(candReader, res.layout);

  // 1. Method lists + protocol extended type arrays.
  std::unordered_map<uint64_t, std::vector<size_t>> permutations;
  for (const auto &ml : inv.methodLists) {
    std::vector<size_t> order(ml.count);
    for (size_t i = 0; i < ml.count; ++i)
      order[i] = i;
    std::stable_sort(order.begin(), order.end(), [&](size_t a, size_t b) {
      return selMap.at(ml.methods[a].selector) < selMap.at(ml.methods[b].selector);
    });
    if (ml.small) {
      std::string body(8 + 12ull * ml.count, '\0');
      uint32_t newFlags = ml.flags | 0x60000003u;
      std::memcpy(body.data(), &newFlags, 4);
      std::memcpy(body.data() + 4, &ml.count, 4);
      for (size_t ni = 0; ni < ml.count; ++ni) {
        const auto &m = ml.methods[order[ni]];
        uint64_t field = ml.address + 8 + 12ull * ni;
        int64_t sOff = int64_t(selMap.at(m.selector) - res.layout.selectorBase);
        int64_t tOff = int64_t(methodTypesMap.at(m.types) - res.layout.selectorBase);
        int64_t iOff = int64_t(m.imp - (field + 8));
        require(m.imp != 0 && sOff >= -(1ll << 31) && sOff < (1ll << 31) && tOff >= 0 && tOff < (1ll << 31) &&
                    iOff >= -(1ll << 31) && iOff < (1ll << 31),
                "small-method-rel-overflow");
        int32_t vals[3] = {int32_t(sOff), int32_t(tOff), int32_t(iOff)};
        std::memcpy(body.data() + 8 + 12ull * ni, vals, 12);
      }
      recipe.byte(ml.address, body, "canonical direct small methods, stable SEL sort and fixed-up flags");
    } else {
      recipe.byte(ml.address, packLE<uint32_t>(ml.flags | 3u), "fixed-up pointer method list");
      for (size_t ni = 0; ni < ml.count; ++ni) {
        const auto &m = ml.methods[order[ni]];
        uint64_t field = ml.address + 8 + 24ull * ni;
        recipe.pointer(field, selMap.at(m.selector));
        recipe.pointer(field + 8, m.typesAddress);
        recipe.pointer(field + 16, m.imp);
      }
    }
    permutations[ml.address] = std::move(order);
  }
  for (const auto &proto : inv.protocols) {
    if (proto.size < 80)
      continue;
    uint64_t ext = candReader.ptr(proto.address + 72);
    if (!ext)
      continue;
    size_t cur = 0;
    for (uint64_t off : {24ull, 32ull, 40ull, 48ull}) {
      uint64_t mAddr = candReader.ptr(proto.address + off);
      if (!mAddr)
        continue;
      const auto &ord = permutations.at(mAddr);
      std::vector<uint64_t> vals(ord.size());
      for (size_t i = 0; i < ord.size(); ++i)
        vals[i] = candReader.ptr(ext + 8 * (cur + i));
      for (size_t ni = 0; ni < ord.size(); ++ni)
        recipe.pointer(ext + 8 * (cur + ni), vals[ord[ni]]);
      cur += ord.size();
    }
  }

  // 2. Selector refs + provider class/metaclass canonical names + external class refs.
  for (const auto &ref : inv.selectorRefs) {
    require(candReader.str(candReader.ptr(ref.address)) == ref.selector, "selref-semantic-drift");
    recipe.pointer(ref.address, selMap.at(ref.selector));
  }
  std::unordered_map<std::string, const ClassRow *> newClassByName;
  std::unordered_map<uint64_t, const ClassRow *> newClassByAddr;
  std::unordered_map<uint64_t, std::string> newOwner;
  for (const auto &cr : inv.classes) {
    newClassByName[cr.name] = &cr;
    newClassByAddr[cr.address] = &cr;
    newOwner[cr.address] = cr.image;
    newOwner[cr.metaclass] = cr.image;
    for (uint64_t obj : {cr.address, cr.metaclass}) {
      uint64_t ro = candReader.ptr(obj + 32) & ~7ull;
      require(candReader.str(candReader.ptr(ro + 24)) == cr.name, "provider-class-name-drift");
      recipe.pointer(ro + 24, clsMap.at(cr.name));
    }
  }
  for (const auto &ref : transfer.at("external_class_references").list()) {
    uint64_t field = parseHexU64(ref.at("field").str()), expectedTgt = parseHexU64(ref.at("target").str());
    const std::string &status = ref.at("replacement_export").at("status").str();
    if (status == "missing_symbol") {
      require(candReader.ptr(field) == expectedTgt, "retained-ext-class-ref-differs");
      continue;
    }
    require(status == "resolved", "ext-class-ref-unresolved");
    const ClassRow *cr = newClassByName.at(ref.at("class").str());
    uint64_t tgt = ref.at("metaclass").boolean() ? cr->metaclass : cr->address;
    require(candReader.ptr(field) == expectedTgt, "ext-class-ref-precond");
    recipe.pointer(field, tgt);
  }

  // 3. Superclass ivar growth projection (objc_emit.py:growth_edits).
  std::unordered_map<uint64_t, int> state;
  std::unordered_map<uint64_t, uint32_t> finalSize;
  std::function<uint32_t(uint64_t)> calcSize = [&](uint64_t addr) -> uint32_t {
    auto it = newClassByAddr.find(addr);
    if (it == newClassByAddr.end()) {
      uint64_t ro = candReader.ptr(addr + 32) & ~7ull;
      return candidate.read(ro + 8, 4).u32(0);
    }
    if (state[addr] == 2)
      return finalSize[addr];
    require(state[addr] != 1, "provider-superclass-cycle");
    state[addr] = 1;
    const ClassRow &cr = *it->second;
    uint64_t parent = candReader.ptr(addr + 8);
    require(parent != 0, "provider-root-class");
    uint32_t supSize = calcSize(parent);
    uint64_t delta = supSize > cr.instanceStart ? (supSize - cr.instanceStart) : 0;
    require(!(delta && (cr.dataFlags & 3u)), "swift-ivar-elision");
    uint64_t maxAlign = 1;
    for (const auto &iv : cr.ivars) {
      require(iv.alignment == 0xffffffffu || iv.alignment <= 31, "bad-ivar-align");
      uint64_t a = (iv.alignment == 0xffffffffu) ? 8ull : (1ull << iv.alignment);
      maxAlign = std::max(maxAlign, a);
    }
    delta = (delta + maxAlign - 1) & ~(maxAlign - 1);
    require(cr.instanceSize + delta <= UINT32_MAX, "grown-instance-overflow");
    uint32_t newStart = uint32_t(cr.instanceStart + delta), newSize = uint32_t(cr.instanceSize + delta);
    if (delta) {
      uint32_t pair[2] = {newStart, newSize};
      recipe.byte(cr.ro + 4, std::string(reinterpret_cast<const char *>(pair), 8), "superclass growth");
      int64_t slide = int64_t(cr.address - cr.sourceAddress);
      for (const auto &iv : cr.ivars)
        recipe.byte(uint64_t(int64_t(iv.offsetStorage) + slide), packLE<uint32_t>(uint32_t(iv.offset + delta)),
                    "inherited ivar growth");
    }
    finalSize[addr] = newSize;
    state[addr] = 2;
    return newSize;
  };
  for (const auto &cr : inv.classes)
    calcSize(cr.address);
  for (const auto &ref : transfer.at("external_class_references").list()) {
    if (ref.at("kind").str() != "class.superclass" ||
        ref.at("replacement_export").at("status").str() == "missing_symbol")
      continue;
    const std::string &prov = ref.at("replacement_export").at("provider").str();
    const std::string &cname = ref.at("class").str();
    const ClassRow *match = nullptr;
    for (const auto &cr : inv.classes)
      if (cr.image == prov && cr.name == cname) {
        require(!match, "ext-superclass-ambig");
        match = &cr;
      }
    require(match != nullptr, "ext-superclass-missing");
    uint32_t fsz = finalSize.at(match->address);
    require(fsz <= ref.at("source_instance_size").u64() &&
                ref.at("subclass").at("instance_start").u64() >= fsz,
            "ext-superclass-grew");
  }

  // 4. Canonical protocol edits + new canonical protocol object.
  std::unordered_map<uint64_t, uint64_t> protoAliases;
  std::map<std::string, std::vector<const ProtocolRow *>> protosByName;
  for (const auto &p : inv.protocols) {
    protoAliases[p.address] = protoObjs.at(p.name);
    protosByName[p.name].push_back(&p);
  }
  for (const auto &pJson : plan.at("providers").list()) {
    const auto &pf = pJson.at("pointer_fixups");
    for (const auto &row : pf.at("rebase_rows").list()) {
      uint64_t addr = row.list().at(2).u64(), tgt = row.list().at(5).u64();
      if (auto it = protoAliases.find(tgt); it != protoAliases.end())
        recipe.pointer(addr, it->second);
    }
    const auto &binds = pf.at("bindings").list();
    for (const auto &row : pf.at("bind_rows").list()) {
      uint64_t addr = row.list().at(2).u64(), tgt = binds.at(size_t(row.list().at(4).u64())).at("target").u64();
      if (auto it = protoAliases.find(tgt); it != protoAliases.end())
        recipe.pointer(addr, it->second);
    }
  }
  uint64_t newProtoAddr = res.layout.slots.at("new_protocol").address;
  const std::string &newProtoName = missing.protocols.at(0);
  const ProtocolRow &srcProto = *protosByName.at(newProtoName).at(0);
  require(srcProto.size == 96, "new-proto-size");
  std::string protoBody(96, '\0');
  uint32_t pSz = 96, pFl = (srcProto.flags & ~0xe0000000u) | 0x60000000u;
  std::memcpy(protoBody.data() + 64, &pSz, 4);
  std::memcpy(protoBody.data() + 68, &pFl, 4);
  uint64_t placedProto = recipe.blob("new_protocol", protoBody);
  require(placedProto == newProtoAddr, "new-proto-alloc-differs");
  for (uint64_t off : {0ull, 8ull, 16ull, 24ull, 32ull, 40ull, 48ull, 56ull, 72ull, 80ull, 88ull}) {
    uint64_t val = candReader.ptr(srcProto.address + off);
    if (off == 0)
      val = protoCls;
    else if (off == 8 || off == 80)
      val = protoMap.at(newProtoName);
    if (auto it = protoAliases.find(val); it != protoAliases.end())
      val = it->second;
    recipe.blobPointer(placedProto + off, val);
  }

  // 5. Category edits (objc_emit.py:category_edits).
  std::set<std::string> replacedSet;
  for (const auto &r : plan.at("path_trie").at("replacements").list())
    replacedSet.insert(r.at("path").str());
  require(!replacedSet.empty() && replacedSet.size() < 128, "replacement-cat-count");

  struct OutgoingCat {
    uint64_t target;
    std::string clsName;
    std::vector<std::pair<std::string, uint64_t>> lists;
  };
  std::vector<OutgoingCat> outgoing;
  std::set<uint64_t> needOwners;
  for (const auto &img : source.images) {
    if (!replacedSet.count(img.path))
      continue;
    for (const auto &sec : cache::sectionsOf(cache::cachedCommands(source, img.address))) {
      if (sec.name != "__objc_catlist" && sec.name != "__objc_nlcatlist")
        continue;
      for (uint64_t off = 0; off < sec.size; off += 8) {
        uint64_t cat = origReader.ptr(sec.address + off);
        uint64_t cls = origReader.ptr(cat + 8);
        uint64_t ro = origReader.ptr(cls + 32) & ~7ull;
        OutgoingCat oc{cls, origReader.str(origReader.ptr(ro + 24)), {}};
        for (const auto &ks : kKinds) {
          uint64_t v = origReader.ptr(cat + ks.catOffset);
          if (v)
            oc.lists.emplace_back(ks.name, v);
        }
        needOwners.insert(cls);
        outgoing.push_back(std::move(oc));
      }
    }
  }
  auto findClassOwners = [&](std::set<uint64_t> rem) {
    std::unordered_map<uint64_t, std::string> owners;
    for (const auto &img : source.images) {
      if (rem.empty())
        break;
      for (const auto &sec : cache::sectionsOf(cache::cachedCommands(source, img.address))) {
        if (sec.name != "__objc_classlist")
          continue;
        for (uint64_t off = 0; off < sec.size; off += 8) {
          uint64_t v = origReader.ptr(sec.address + off);
          if (rem.erase(v))
            owners[v] = img.path;
        }
      }
    }
    require(rem.empty(), "unaffected-cat-class-owner-missing");
    return owners;
  };
  auto owners = findClassOwners(needOwners);

  struct CatEntry {
    uint64_t list;
    uint16_t imgIdx;
    size_t sourceOrder = 0;
  };
  struct CatGroup {
    uint64_t clsAddr, roField;
    std::string kind, baseOwner;
    std::vector<CatEntry> entries, incoming, providerCats;
    std::set<uint64_t> retired;
    std::vector<size_t> retiredPos;
  };
  std::map<std::pair<uint64_t, std::string>, size_t> groupIdx;
  std::vector<CatGroup> groups;
  auto getGroup = [&](uint64_t cls, const std::string &kind) -> CatGroup & {
    auto key = std::make_pair(cls, kind);
    if (auto it = groupIdx.find(key); it != groupIdx.end())
      return groups[it->second];
    const KindSpec *ks = nullptr;
    for (const auto &k : kKinds)
      if (kind == k.name)
        ks = &k;
    require(ks != nullptr, "unknown-cat-kind", kind);
    uint64_t tgt = ks->isMeta ? candReader.ptr(cls) : cls;
    uint64_t ro = candReader.ptr(tgt + 32) & ~7ull;
    uint64_t base = candReader.ptr(ro + ks->roOffset);
    std::string owner;
    if (auto it = newOwner.find(tgt); it != newOwner.end())
      owner = it->second;
    else if (auto it = owners.find(cls); it != owners.end())
      owner = it->second;
    require(!owner.empty(), "cat-target-owner-unknown");
    CatGroup g{cls, ro + ks->roOffset, kind, owner, {}, {}, {}, {}, {}};
    for (const auto &item : candReader.lists(base)) {
      const std::string &img = item.imageIndex ? srcInfo.origObjcOrder.at(*item.imageIndex) : owner;
      g.entries.push_back({item.address, finalIndexes.at(img), 0});
    }
    groupIdx[key] = groups.size();
    groups.push_back(std::move(g));
    return groups.back();
  };

  for (const auto &oc : outgoing) {
    for (const auto &[kind, listAddr] : oc.lists) {
      CatGroup &g = getGroup(oc.target, kind);
      size_t matches = 0, pos = 0;
      for (size_t i = 0; i < g.entries.size(); ++i)
        if (g.entries[i].list == listAddr) {
          ++matches;
          pos = i;
        }
      require(matches == 1, "retired-cat-not-attached-once");
      g.retired.insert(listAddr);
      g.retiredPos.push_back(pos);
    }
  }
  for (const auto &cat : transfer.at("incoming").list()) {
    const ClassRow *cr = newClassByName.at(cat.at("class").str());
    uint64_t catAddr = parseHexU64(cat.at("category_address").str());
    recipe.pointer(catAddr + 8, cr->address);
    uint16_t imgIdx = finalIndexes.at(cat.at("image").str());
    for (const auto &item : cat.at("lists").list()) {
      CatGroup &g = getGroup(cr->address, item.at("kind").str());
      uint64_t val = item.at("address").u64();
      size_t ord = SIZE_MAX;
      const auto &se = item.at("source_entries").list();
      for (size_t i = 0; i < se.size(); ++i)
        if (se[i].at("address").u64() == val) {
          ord = i;
          break;
        }
      require(ord != SIZE_MAX, "incoming-cat-order-missing");
      g.incoming.push_back({val, imgIdx, ord});
    }
  }
  for (const auto &cat : inv.categories) {
    uint64_t cls = candReader.ptr(cat.address + 8);
    uint64_t ro = candReader.ptr(cls + 32) & ~7ull;
    std::string cname = candReader.str(candReader.ptr(ro + 24));
    require(cat.classBindSymbol == "_OBJC_CLASS_$_" + cname, "provider-cat-target-differs", cname);
    if (!newOwner.count(cls) && !owners.count(cls)) {
      auto more = findClassOwners({cls});
      owners.insert(more.begin(), more.end());
    }
    uint16_t imgIdx = finalIndexes.at(cat.image);
    for (const auto &item : cat.lists) {
      CatGroup &g = getGroup(cls, item.kind);
      g.providerCats.push_back({item.address, imgIdx, 0});
    }
  }

  std::optional<uint64_t> emptyListAddr;
  for (auto &g : groups) {
    std::vector<CatEntry> base;
    for (const auto &e : g.entries)
      if (!g.retired.count(e.list))
        base.push_back(e);
    std::stable_sort(g.incoming.begin(), g.incoming.end(),
                     [](const CatEntry &a, const CatEntry &b) { return a.sourceOrder < b.sourceOrder; });
    std::vector<std::pair<uint64_t, uint16_t>> finalEntries;
    auto appendEnt = [&](const std::vector<CatEntry> &v) {
      for (const auto &e : v)
        finalEntries.emplace_back(e.list, e.imgIdx);
    };
    if (newOwner.count(g.clsAddr)) {
      if (base.empty() && g.kind.find("Methods") != std::string::npos) {
        if (!emptyListAddr) {
          uint32_t sent[2] = {3, 0};
          emptyListAddr = recipe.blob("category_lists", std::string(reinterpret_cast<const char *>(sent), 8));
        }
        base.push_back({*emptyListAddr, finalIndexes.at(g.baseOwner), 0});
      }
      appendEnt(g.incoming);
      appendEnt(g.providerCats);
      appendEnt(base);
    } else {
      require(g.incoming.empty(), "incoming-cat-targets-unaffected");
      if (!g.retiredPos.empty()) {
        size_t before = *std::min_element(g.retiredPos.begin(), g.retiredPos.end());
        for (size_t i = 0; i < before; ++i)
          if (!g.retired.count(g.entries[i].list))
            finalEntries.emplace_back(g.entries[i].list, g.entries[i].imgIdx);
        appendEnt(g.providerCats);
        for (size_t i = before; i < g.entries.size(); ++i)
          if (!g.retired.count(g.entries[i].list))
            finalEntries.emplace_back(g.entries[i].list, g.entries[i].imgIdx);
      } else {
        appendEnt(g.providerCats);
        appendEnt(base);
      }
    }
    require(!finalEntries.empty(), "empty-attached-list");
    std::set<uint64_t> uniq;
    for (auto [l, _] : finalEntries)
      require(uniq.insert(l).second, "dup-attached-list");
    uint64_t start = (recipe.cursor("category_lists") + 7) & ~7ull;
    uint64_t placed = recipe.blob("category_lists", relativeListBlob(start, finalEntries));
    require(placed == start, "category-blob-moved");
    recipe.pointer(g.roField, placed | 1ull);
  }

  // 6. Provider image_info flags |= 9.
  for (const auto &img : inv.images) {
    if (!img.hasInfo)
      continue;
    uint32_t newFlags = img.sourceFlags | 9u;
    recipe.byte(img.infoAddress + 4, packLE<uint32_t>(newFlags), "optimized image and preattached category flags");
    std::string iiBytes(8, '\0');
    std::memcpy(iiBytes.data() + 4, &newFlags, 4);
    res.tablesInput.imageInfo.push_back({img.path, std::move(iiBytes)});
  }

  recipe.finish(res);

  // Build TablesInput for global-objc.
  res.tablesInput.replacedImages.assign(replacedSet.begin(), replacedSet.end());
  for (const auto &c : inv.classes)
    res.tablesInput.classes.push_back({c.name, clsMap.at(c.name), c.address, c.image});
  for (const auto &p : inv.protocols)
    res.tablesInput.protocols.push_back({p.name, protoMap.at(p.name), protoObjs.at(p.name), p.image});
  for (const auto &[name, addr] : addedSels)
    res.tablesInput.selectors.push_back({name, addr});

  if (keepArtifacts) {
    worker::writeNew((scratch / "metadata-layout.json").string(), json::dump(res.layoutDoc) + "\n");
    fs::create_directories(scratch / "canonical-additions");
    const std::pair<const char *, const char *> poolFiles[3] = {
        {"selector_names", "selectors.bin"}, {"class_names", "classes.bin"}, {"protocol_names", "protocols.bin"}};
    for (const auto &b : res.namePoolBlobs)
      for (auto [slot, fname] : poolFiles)
        if (b.reservation == slot)
          worker::writeNew((scratch / "canonical-additions" / fname).string(), b.data);
  }
  return res;
}

namespace {

json::Value readJsonFile(const fs::path &p) {
  cache::MappedFile mf(p.string());
  return json::parse(std::string_view(reinterpret_cast<const char *>(mf.bytes().data), mf.bytes().size));
}

int run() {
  std::string sourcePath = hao_req_string("source-family"), candPath = hao_req_string("candidate-family"),
              planPath = hao_req_string("plan"), transferPath = hao_req_string("transfer"),
              swiftCat = hao_req_string_or("swift-catalog", ""),
              swiftWriter = hao_req_string_or("swift-table-writer", ""),
              relocate = hao_req_string_or("relocate", ""),
              runtimeObj = hao_req_string_or("runtime-o", ""),
              witnessTpl = hao_req_string_or("witness-template", ""),
              disasmLib = hao_req_string_or("disasm-lib", "");
  int64_t images = hao_req_int("images"), subcaches = hao_req_int("subcaches"), atlasSize = hao_req_int("atlas-size");
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  hao_phase_t phase = {"metadata", "items", HAO_UNKNOWN, 1};
  hao_plan(&phase, 1);
  hao_phase("metadata");
  return worker::guarded([&]() -> int {
    fs::path out = hao_out();
    require(fs::is_empty(out), "output-not-empty", out.string());
    Family source(sourcePath);
    Family candidate(candPath, cache::Contract{uint32_t(images), uint32_t(subcaches)});
    json::Value plan = readJsonFile(planPath);
    json::Value transfer = readJsonFile(transferPath);

    std::vector<std::unique_ptr<cache::MappedFile>> provFiles;
    std::vector<std::unique_ptr<cache::Provider>> provObjs;
    std::vector<const cache::Provider *> provPtrs;
    for (const auto &row : plan.at("providers").list()) {
      auto mf = std::make_unique<cache::MappedFile>(row.at("input_path").str());
      auto pr = std::make_unique<cache::Provider>(row.at("key").str(), mf->bytes(), row.at("path").str());
      provPtrs.push_back(pr.get());
      provFiles.push_back(std::move(mf));
      provObjs.push_back(std::move(pr));
    }

    SwiftHelpers helpers{swiftWriter, "", relocate, "", runtimeObj, "", witnessTpl, "", disasmLib, ""};
    MetadataResult res = prepareMetadata(source, candidate, plan, transfer, provPtrs, uint64_t(atlasSize), swiftCat,
                                         "", helpers, out.string(), true);
    source.unchanged();
    candidate.unchanged();

    // Write compact comparison report (hashes of every blob, counts, edits) for seam verification.
    json::Object rep;
    auto blobHashes = [](const std::vector<assemble::Blob> &bs) {
      json::Array arr;
      for (const auto &b : bs) {
        json::Object o;
        o.set("reservation", b.reservation);
        o.set("address", b.address);
        o.set("size", b.data.size());
        o.set("sha256", cache::Sha256::hexOf(Span(b.data)));
        arr.emplace_back(std::move(o));
      }
      return arr;
    };
    auto byteHashes = [](const std::vector<assemble::ByteEdit> &es) {
      cache::Sha256 h;
      for (const auto &e : es) {
        h.update(&e.address, 8);
        h.update(Span(e.before));
        h.update(Span(e.after));
      }
      return h.hex();
    };
    auto ptrHashes = [](const std::vector<assemble::PointerEdit> &es) {
      cache::Sha256 h;
      for (const auto &e : es) {
        h.update(&e.address, 8);
        h.update(&e.expected, 8);
        h.update(&e.target, 8);
        uint8_t fl = (e.memberBefore ? 1 : 0) | (e.memberAfter ? 2 : 0);
        h.update(&fl, 1);
      }
      return h.hex();
    };
    auto newPtrHashes = [](const std::vector<assemble::NewPointer> &es) {
      cache::Sha256 h;
      for (const auto &e : es) {
        h.update(&e.address, 8);
        h.update(&e.target, 8);
      }
      return h.hex();
    };
    rep.set("provider_blobs", blobHashes(res.providerBlobs));
    rep.set("provider_byte_edits", res.providerByteEdits.size());
    rep.set("provider_byte_edits_sha256", byteHashes(res.providerByteEdits));
    rep.set("provider_ptr_edits", res.providerPointerEdits.size());
    rep.set("provider_ptr_edits_sha256", ptrHashes(res.providerPointerEdits));
    rep.set("provider_new_ptrs", res.providerNewPointers.size());
    rep.set("provider_new_ptrs_sha256", newPtrHashes(res.providerNewPointers));
    rep.set("tables_input_classes", res.tablesInput.classes.size());
    rep.set("tables_input_protocols", res.tablesInput.protocols.size());
    rep.set("tables_input_selectors", res.tablesInput.selectors.size());
    rep.set("tables_input_imageinfo", res.tablesInput.imageInfo.size());
    if (res.swift) {
      const auto &sw = *res.swift;
      rep.set("swift_blobs", blobHashes(sw.blobs));
      rep.set("swift_byte_edits", sw.byteEdits.size());
      rep.set("swift_byte_edits_sha256", byteHashes(sw.byteEdits));
      rep.set("swift_ptr_edits", sw.pointerEdits.size());
      rep.set("swift_ptr_edits_sha256", ptrHashes(sw.pointerEdits));
      rep.set("swift_new_ptrs", sw.newPointerFields.size());
      rep.set("swift_new_ptrs_sha256", newPtrHashes(sw.newPointerFields));
      rep.set("swift_original_keys", sw.originalKeys);
      rep.set("swift_total_keys", sw.totalKeys);
      rep.set("swift_class_records", sw.classRecords);
      rep.set("swift_class_globals", sw.classGlobals);
      rep.set("swift_changed_initializers", sw.changedInitializers);
      rep.set("guest_provider_offset", sw.guestProviderOffset);
      rep.set("guest_region_offset", sw.guestRegionOffset);
      rep.set("guest_region_size", sw.guestRegionSize);
    }
    worker::writeNew((out / "report.json").string(), json::dump(json::Value(std::move(rep))) + "\n");
    return hao_done();
  });
}

cache::Operation operation("metadata", run);

} // namespace
} // namespace metadata
