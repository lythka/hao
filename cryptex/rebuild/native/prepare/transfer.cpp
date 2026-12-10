// The ObjC transfer plan: which categories of other cache images attach to classes that a provider replaces, how
// their lists go onto the replacement classes, and which outside references point at the replaced classes. A
// symbolic plan only; it writes and changes nothing. The rules are those of dyld_rebuild/objc_transfer.py.
#include "transfer.h"
#include "../core/macho.h"
#include <algorithm>
#include <set>

namespace prepare {

namespace {

struct Kind {
  const char *name;
  uint64_t categoryOffset;
  bool meta;
  uint64_t roOffset;
};
const Kind KINDS[] = {{"instanceMethods", 16, false, 32}, {"classMethods", 24, true, 32}, {"protocols", 32, false, 40},
                      {"instanceProperties", 40, false, 64}, {"classProperties", 48, true, 64}};

bool endsWith(std::string_view text, std::string_view tail) {
  return text.size() >= tail.size() && text.substr(text.size() - tail.size()) == tail;
}

uint64_t parseHex(const json::Value &value) { return strtoull(value.str().c_str(), nullptr, 16); }

// ObjC structures read through an image's own pointer rules: a cache image (slid pointers, selectors as offsets
// from the selector base) or a library on disk (binds and rebases).
class Reader {
public:
  std::optional<uint64_t> selectorBase;
  virtual ~Reader() = default;
  virtual Span read(uint64_t address, uint64_t size) const = 0;
  virtual uint64_t ptr(uint64_t address) const = 0;
  virtual std::string_view text(uint64_t address) const = 0; // up to the NUL, at most 65535 bytes
  virtual json::Value reference(uint64_t address) const { return O({{"address", hex(ptr(address))}}); }

  uint64_t number(uint64_t address) const { return read(address, 8).u64(0); }
  uint32_t word(uint64_t address) const { return read(address, 4).u32(0); }
  std::string string(uint64_t address) const {
    require(address != 0, "objc-null-string");
    std::string_view value = text(address);
    require(validUtf8(value), "objc-string-not-utf8");
    return std::string(value);
  }

  // The lists a class_ro field names: one list, or a relative list of lists with the image index of each.
  json::Array lists(uint64_t value) const {
    json::Array result;
    if (!value)
      return result;
    if (!(value & 1)) {
      result.push_back(O({{"address", value}, {"image_index", json::Value()}}));
      return result;
    }
    uint64_t address = value & ~1ull;
    Span head = read(address, 8);
    uint32_t count = head.u32(4);
    require(head.u32(0) == 8 && count > 0 && count <= 65535, "relative-list-list-header");
    std::set<uint64_t> seen;
    for (uint32_t i = 0; i < count; i++) {
      uint64_t field = address + 8 + 8ull * i;
      uint64_t raw = number(field);
      int64_t delta = static_cast<int64_t>(raw) >> 16; // 48 signed bits
      uint64_t target = field + static_cast<uint64_t>(delta);
      read(target, 8);
      require(seen.insert(target).second, "relative-list-attachment-duplicate");
      result.push_back(O({{"address", target}, {"image_index", raw & 65535}}));
    }
    return result;
  }

  json::Value methods(uint64_t address) const {
    Span head = read(address, 8);
    uint32_t flags = head.u32(0), count = head.u32(4);
    bool small = flags & 0x80000000u, typeOffsets = flags & 0x20000000u;
    uint32_t stride = flags & 0xfffc;
    require(count <= 100000 && stride == (small ? 12u : 24u), "method-list-layout");
    require((flags & ~0xe000ffffu) == 0, "method-list-flags", [&] { return hex(flags) + " " + hex(address); });
    require(!(flags & 0x40000000u) || small, "direct-selectors-on-big-method-list");
    require(!typeOffsets || (small && selectorBase), "type-offsets-outside-cache-small-list");
    read(address + 8, static_cast<uint64_t>(stride) * count);
    json::Array rows;
    for (uint32_t i = 0; i < count; i++) {
      uint64_t entry = address + 8 + static_cast<uint64_t>(i) * stride, selector, types, imp;
      if (small) {
        Span row = read(entry, 12);
        if (selectorBase) {
          require(flags & 0x40000000u, "cached-relative-selectors-without-direct-flag");
          selector = *selectorBase + row.u32(0);
        } else {
          // The runtime decides directness by the shared-cache range; a library cut from a cache keeps the
          // flag but uses selector references.
          selector = ptr(entry + static_cast<uint64_t>(static_cast<int64_t>(row.i32(0))));
        }
        types = typeOffsets ? *selectorBase + row.u32(4) : entry + 4 + static_cast<uint64_t>(static_cast<int64_t>(row.i32(4)));
        imp = entry + 8 + static_cast<uint64_t>(static_cast<int64_t>(row.i32(8)));
      } else {
        selector = ptr(entry), types = ptr(entry + 8), imp = ptr(entry + 16);
      }
      rows.push_back(O({{"selector", string(selector)}, {"types", string(types)}, {"imp", hex(imp)}}));
    }
    return O({{"address", hex(address)}, {"flags", hex(flags)}, {"entries", std::move(rows)}});
  }

  json::Value properties(uint64_t address) const {
    Span head = read(address, 8);
    uint32_t count = head.u32(4);
    require(head.u32(0) == 16 && count <= 100000, "property-list");
    read(address + 8, count * 16ull);
    json::Array rows;
    for (uint32_t i = 0; i < count; i++)
      rows.push_back(O({{"name", string(ptr(address + 8 + i * 16ull))}, {"attributes", string(ptr(address + 16 + i * 16ull))}}));
    return O({{"address", hex(address)}, {"entries", std::move(rows)}});
  }

  json::Value protocols(uint64_t address) const {
    uint64_t count = number(address);
    require(count <= 100000, "protocol-count");
    read(address + 8, count * 8);
    json::Array rows;
    for (uint64_t i = 0; i < count; i++) {
      uint64_t field = address + 8 + i * 8;
      json::Value ref = reference(field);
      if (auto *symbol = ref.find("symbol")) {
        static const std::string_view prefix = "_OBJC_PROTOCOL_$_";
        require(symbol->str().compare(0, prefix.size(), prefix) == 0 && ref.at("addend").i64() == 0,
                "non-protocol-symbol-in-protocol-list");
        rows.push_back(O({{"name", symbol->str().substr(prefix.size())}, {"binding", ref}}));
      } else {
        rows.push_back(O({{"name", string(ptr(ptr(field) + 8))}}));
      }
    }
    return O({{"address", hex(address)}, {"entries", std::move(rows)}});
  }

  json::Value contents(std::string_view kind, uint64_t address) const {
    return endsWith(kind, "Methods") ? methods(address) : kind == "protocols" ? protocols(address) : properties(address);
  }

  json::Value ivars(uint64_t list, json::Object &storage) const {
    json::Array rows;
    if (!list)
      return rows;
    Span head = read(list, 8);
    uint32_t count = head.u32(4);
    require(head.u32(0) == 32 && count <= 100000, "ivar-list");
    for (uint32_t i = 0; i < count; i++) {
      uint64_t field = list + 8 + 32ull * i;
      Span sizes = read(field + 24, 8);
      std::string name = string(ptr(field + 8));
      storage.set(name, hex(ptr(field)));
      rows.push_back(O({{"name", name}, {"types", string(ptr(field + 16))}, {"offset", word(ptr(field))},
                        {"size", sizes.u32(4)}, {"alignment", sizes.u32(0)}}));
    }
    return rows;
  }

  json::Value classInfo(uint64_t address) const {
    uint64_t roBits = ptr(address + 32), ro = roBits & ~7ull;
    Span head = read(ro, 16);
    require(head.u32(12) == 0, "class-ro-reserved");
    json::Object baseLists;
    for (auto &kind : KINDS) {
      if (kind.meta)
        continue;
      json::Array rows;
      for (auto &entry : lists(ptr(ro + kind.roOffset))) {
        json::Value row = entry;
        row.dict().set("content", contents(kind.name, entry.at("address").u64()));
        rows.push_back(std::move(row));
      }
      baseLists.set(kind.name, std::move(rows));
    }
    json::Object storage;
    json::Value ivarRows = ivars(ptr(ro + 48), storage);
    return O({{"address", hex(address)}, {"isa", reference(address)}, {"superclass", reference(address + 8)},
              {"ro_address", hex(ro)}, {"ro_flags", hex(head.u32(0))}, {"data_flags", roBits & 7},
              {"instance_start", head.u32(4)}, {"instance_size", head.u32(8)}, {"name", string(ptr(ro + 24))},
              {"cache_words", json::Array{hex(number(address + 16)), hex(number(address + 24))}},
              {"base_lists", std::move(baseLists)}, {"ivars", std::move(ivarRows)},
              {"ivar_offset_storage", std::move(storage)}});
  }
};

class CachedReader : public Reader {
  struct Range {
    uint64_t lo, hi, mask, add;
  };
  std::vector<Range> slides;

public:
  const Family &family;
  std::vector<const std::string *> objcImages; // by ObjC header-info index

  explicit CachedReader(const Family &f) : family(f) {
    for (auto &file : family.files)
      for (size_t i = 0; i < file->mappings.size(); i++) {
        if (!file->slides[i].size)
          continue;
        Span header = file->bytes().sub(file->slides[i].offset, 40);
        require(header.u32(0) == 2, "only-slide-v2");
        const Mapping &m = file->mappings[i];
        slides.push_back({m.address, m.address + m.size, header.u64(24), header.u64(32)});
      }
    Span main = family.main().bytes();
    uint64_t offset = main.u64(464), size = main.u64(472);
    require(size == 72 || size == 136, "objc-optimization-header-extent");
    uint64_t options = add(family.base, offset);
    Span raw = family.read(options, 72);
    require(raw.u32(0) == (size == 72 ? 2u : 4u) && raw.u32(4) == 6, "objc-optimization-header-version");
    selectorBase = family.base + raw.u64(48);
    uint64_t info = family.base + raw.u64(8);
    Span head = family.read(info, 8);
    uint32_t count = head.u32(0), stride = head.u32(4);
    require(count > 0 && count < 65536 && (stride == 16 || stride == 24), "objc-header-info-array");
    for (uint32_t i = 0; i < count; i++) {
      uint64_t field = info + 8 + static_cast<uint64_t>(i) * stride;
      auto index = family.imageAt(field + static_cast<uint64_t>(family.read(field, 8).i64(0)));
      require(index.has_value(), "objc-header-index-without-image");
      objcImages.push_back(&family.images[*index].path);
    }
  }
  Span read(uint64_t address, uint64_t size) const override { return family.read(address, size); }
  uint64_t ptr(uint64_t address) const override {
    uint64_t raw = number(address);
    for (auto &r : slides)
      if (r.lo <= address && address < r.hi) {
        raw &= ~r.mask;
        return raw ? raw + r.add : 0;
      }
    return raw;
  }
  std::string_view text(uint64_t address) const override { return family.cstringAt(address, 65536); }
};

class DiskObjc : public Reader {
public:
  const DiskReader &disk;
  explicit DiskObjc(const DiskReader &d) : disk(d) {}
  Span read(uint64_t address, uint64_t size) const override { return disk.read(address, size); }
  uint64_t ptr(uint64_t address) const override { return disk.ptr(address); }
  std::string_view text(uint64_t address) const override {
    for (auto &s : disk.segments)
      if (within(s.address, s.fileSize, address, 1)) {
        Span window = disk.data.sub(s.fileOffset + (address - s.address),
                                    std::min<uint64_t>(65536, s.fileSize - (address - s.address)));
        auto *nul = static_cast<const uint8_t *>(std::memchr(window.data, 0, window.size));
        require(nul != nullptr, "objc-string-exceeds-limit");
        return {reinterpret_cast<const char *>(window.data), static_cast<size_t>(nul - window.data)};
      }
    refuse("unmapped-image-address", hex(address));
  }
  // A bound pointer stays symbolic; one bound to the image's own plain export also has its address.
  json::Value reference(uint64_t address) const override {
    auto bound = disk.binds.find(address);
    if (bound == disk.binds.end())
      return O({{"address", hex(ptr(address))}});
    const Binding &b = bound->second;
    json::Value result = O({{"symbol", b.symbol}, {"provider", b.provider}, {"addend", b.addend}, {"weak_import", b.weakImport}});
    if (b.provider == disk.image.installName) {
      auto e = disk.image.exports.find(b.symbol);
      if (e != disk.image.exports.end() && e->second.flags == 0)
        result.dict().set("address", hex(disk.base + e->second.value + static_cast<uint64_t>(b.addend)));
    }
    return result;
  }
};

// A static lookup among the providers only: the image itself, named reexports, then reexported libraries.
json::Value resolveAmong(const std::map<std::string, const Image *> &images, const std::string &path,
                         const std::string &symbol, std::vector<std::pair<std::string, std::string>> ancestors = {}) {
  require(ancestors.size() < 512, "reexport-depth");
  auto key = std::make_pair(path, symbol);
  require(std::find(ancestors.begin(), ancestors.end(), key) == ancestors.end(), "reexport-cycle",
          [&] { return path + " " + symbol; });
  auto found = images.find(path);
  if (found == images.end())
    return O({{"status", "missing_input"}, {"path", path}, {"symbol", symbol}});
  const Image &image = *found->second;
  ancestors.push_back(key);
  auto entry = image.exports.find(symbol);
  if (entry != image.exports.end()) {
    const Export &e = entry->second;
    if (e.flags & 8) {
      require(e.ordinal >= 1 && e.ordinal <= image.dependencies.size(), "reexport-ordinal");
      return resolveAmong(images, image.dependencies[e.ordinal - 1].path, e.importedName.empty() ? symbol : e.importedName,
                          ancestors);
    }
    if (e.flags & 0x33)
      return O({{"status", "unsupported_kind"}, {"path", path}, {"symbol", symbol}, {"flags", e.flags}});
    return O({{"status", "resolved"}, {"provider", path}, {"symbol", symbol}, {"input_offset", hex(e.value)}, {"flags", e.flags}});
  }
  for (auto &dep : image.dependencies)
    if (dep.command == LC_REEXPORT_DYLIB) {
      json::Value result = resolveAmong(images, dep.path, symbol, ancestors);
      if (result.at("status").str() != "missing_symbol")
        return result;
    }
  return O({{"status", "missing_symbol"}, {"path", path}, {"symbol", symbol}});
}

// The attached lists of the source class with the replacement's base list in place of the source's own:
// precedence and each preserved category's image stay exactly as they were.
json::Array transferEntries(const json::Array &source, const std::vector<uint64_t> &incoming, const json::Array &destination,
                            const std::string &destinationIndex) {
  std::set<uint64_t> incomingSet(incoming.begin(), incoming.end()), addresses;
  require(incomingSet.size() == incoming.size(), "incoming-category-list-duplicate");
  for (auto &entry : source)
    require(addresses.insert(entry.at("address").u64()).second, "source-attached-list-duplicate");
  for (uint64_t a : incoming)
    require(addresses.count(a) == 1, "incoming-list-absent");
  require(source.size() - incoming.size() == 1, "source-base-not-exactly-one-list");
  // No base list: the replacement class has none of this kind, and the result is the categories only.
  require(destination.size() <= 1, "replacement-has-several-base-lists");
  json::Array result;
  for (auto &entry : source) {
    if (incomingSet.count(entry.at("address").u64())) {
      json::Value row = entry;
      row.dict().set("origin", "preserved_category");
      result.push_back(std::move(row));
    } else if (!destination.empty()) {
      json::Value row = destination[0];
      row.dict().set("image_index", destinationIndex);
      row.dict().set("origin", "replacement_base");
      result.push_back(std::move(row));
    }
  }
  return result;
}

// dyld's adjustment of an ordinary ObjC class whose superclass grew. Never a shrink; a Swift class that would
// have to grow needs a plan of its own.
json::Value projectIvarGrowth(const json::Value &info, uint64_t superclassSize) {
  require(superclassSize < (1ull << 32), "superclass-size-overflow");
  uint64_t start = info.at("instance_start").u64();
  uint64_t delta = superclassSize > start ? superclassSize - start : 0;
  require(!((info.at("data_flags").u64() & 3) && delta), "swift-ivar-elision-needs-a-plan",
          [&] { return info.at("name").str(); });
  uint64_t alignment = 1;
  for (auto &ivar : info.at("ivars").list()) {
    uint64_t a = ivar.at("alignment").u64();
    require(a == 0xffffffff || a <= 31, "ivar-alignment");
    alignment = std::max<uint64_t>(alignment, a == 0xffffffff ? 8 : 1ull << a);
  }
  delta = (delta + alignment - 1) & ~(alignment - 1);
  require(info.at("instance_size").u64() + delta < (1ull << 32), "grown-instance-size-overflow");
  json::Object offsets;
  for (auto &ivar : info.at("ivars").list())
    offsets.set(ivar.at("name").str(), ivar.at("offset").u64() + delta);
  return O({{"delta", delta}, {"instance_start", start + delta}, {"instance_size", info.at("instance_size").u64() + delta},
            {"ivar_offsets", std::move(offsets)}});
}

struct Sections {
  const std::string *path;
  std::vector<SectionRef> rows;
};

// The work of one plan, step by step; the members are what the steps hand on.
struct Transfer {
  const Family &family;
  const std::vector<ProviderInput> &providers;
  const std::set<std::string> &targets;
  CachedReader source;
  std::vector<Sections> imageSections;
  std::map<uint64_t, const std::string *> targetClasses; // class or metaclass of a replaced image -> that image
  std::map<std::string, const Image *> providerImages;
  std::map<std::string, std::unique_ptr<DiskObjc>> readers;
  uint64_t scanned = 0;
  json::Array inventory, supplemental, plans, references, ivarAudit;
  struct Group {
    std::string target, name;
    std::vector<size_t> categories; // indexes into inventory
  };
  std::vector<Group> groups;

  Transfer(const Family &f, const std::vector<ProviderInput> &p, const std::set<std::string> &t)
      : family(f), providers(p), targets(t), source(f) {
    for (auto &provider : providers) {
      providerImages.emplace(provider.image->canonical, &provider.image->reader.image);
      readers.emplace(provider.image->canonical, std::make_unique<DiskObjc>(provider.image->reader));
    }
  }

  // Classlist membership, not where the bytes lie, says which image a class belongs to.
  void readSections() {
    for (auto &image : family.images) {
      imageSections.push_back({&image.path, sectionsOf(cachedCommands(family, image.address))});
      if (!targets.count(image.path))
        continue;
      for (auto &section : imageSections.back().rows) {
        if (section.name != "__objc_classlist")
          continue;
        require(section.size % 8 == 0, "classlist-unaligned");
        for (uint64_t field = section.address; field < section.address + section.size; field += 8) {
          uint64_t cls = source.ptr(field);
          targetClasses[cls] = &image.path;
          targetClasses[source.ptr(cls)] = &image.path;
        }
      }
    }
  }

  // One category of another image that attaches to a replaced class, with the lists it brings.
  json::Value incomingCategory(const std::string &path, const std::string &target, uint64_t field, uint64_t cat, uint64_t cls) {
    json::Value info = source.classInfo(cls);
    json::Array lists;
    for (auto &kind : KINDS) {
      uint64_t attached = source.ptr(cat + kind.categoryOffset);
      if (!attached)
        continue;
      uint64_t targetClass = kind.meta ? source.ptr(cls) : cls;
      uint64_t ro = source.ptr(targetClass + 32) & ~7ull;
      json::Array entries = source.lists(source.ptr(ro + kind.roOffset));
      const json::Value *own = nullptr;
      unsigned matches = 0;
      for (auto &entry : entries) {
        if (entry.at("address").u64() == attached)
          own = &entry, matches++;
        require(entry.at("image_index").isInteger() && entry.at("image_index").u64() < source.objcImages.size(),
                "objc-image-index-missing");
      }
      require(matches == 1, "incoming-category-not-attached-once");
      require(*source.objcImages[own->at("image_index").u64()] == path, "category-owner-index-mismatch");
      lists.push_back(O({{"kind", kind.name}, {"address", attached}, {"source_entries", entries},
                         {"content", source.contents(kind.name, attached)}}));
    }
    return O({{"target_image", target}, {"image", path}, {"category_address", hex(cat)},
              {"category_pointer_field", hex(field)}, {"category", source.string(source.ptr(cat))},
              {"class", info.at("name")}, {"class_address", hex(cls)}, {"lists", std::move(lists)}});
  }

  void scanCategories() {
    for (auto &image : imageSections) {
      if (targets.count(*image.path))
        continue;
      for (auto &section : image.rows) {
        if (section.name != "__objc_catlist" && section.name != "__objc_nlcatlist")
          continue;
        require(section.size % 8 == 0, "category-list-unaligned");
        for (uint64_t field = section.address; field < section.address + section.size; field += 8) {
          scanned++;
          uint64_t cat = source.ptr(field), cls = source.ptr(cat + 8);
          auto owner = targetClasses.find(cls);
          if (owner == targetClasses.end())
            continue;
          json::Value category = incomingCategory(*image.path, *owner->second, field, cat, cls);
          const std::string &name = category.at("class").str();
          auto group = std::find_if(groups.begin(), groups.end(),
                                    [&](const Group &g) { return g.target == *owner->second && g.name == name; });
          if (group == groups.end())
            group = groups.insert(groups.end(), Group{*owner->second, name, {}});
          group->categories.push_back(inventory.size());
          inventory.push_back(std::move(category));
        }
      }
    }
  }

  // Categories the providers themselves bring for the same classes.
  void scanProviderCategories() {
    for (auto &provider : providers) {
      const DiskObjc &reader = *readers.at(provider.image->canonical);
      for (auto &section : reader.disk.sections) {
        if (section.name != "__objc_catlist" && section.name != "__objc_nlcatlist")
          continue;
        require(section.size % 8 == 0, "replacement-category-section-unaligned");
        for (uint64_t field = section.address; field < section.address + section.size; field += 8) {
          uint64_t cat = reader.ptr(field);
          json::Value ref = reader.reference(cat + 8);
          auto *symbol = ref.find("symbol");
          for (auto &group : groups) {
            if (!symbol || symbol->str() != "_OBJC_CLASS_$_" + group.name)
              continue;
            json::Array lists;
            for (auto &kind : KINDS)
              if (uint64_t list = reader.ptr(cat + kind.categoryOffset))
                lists.push_back(O({{"kind", kind.name}, {"address", list}, {"content", reader.contents(kind.name, list)}}));
            supplemental.push_back(O({{"image", provider.image->canonical}, {"class", group.name},
                                      {"category", reader.string(reader.ptr(cat))}, {"category_address", hex(cat)},
                                      {"class_reference", ref}, {"lists", std::move(lists)}}));
          }
        }
      }
    }
  }

  // The lists of one kind of one class in their final lookup order.
  json::Value transferKind(const Kind &kind, const Group &group, const std::string &provider, const json::Value &destination,
                           const json::Value &newMeta, const json::Array &supplements) {
    std::vector<const json::Value *> lists;
    for (size_t index : group.categories)
      for (auto &item : inventory[index].at("lists").list())
        if (item.at("kind").str() == kind.name)
          lists.push_back(&item);
    if (lists.empty())
      return json::Value();
    const json::Value &sourceEntries = lists[0]->at("source_entries");
    std::vector<uint64_t> incoming;
    for (auto *item : lists) {
      require(item->at("source_entries") == sourceEntries, "attached-list-views-inconsistent");
      incoming.push_back(item->at("address").u64());
    }
    std::string_view name = kind.name;
    const char *destinationKind = name == "classMethods" ? "instanceMethods" : name == "classProperties" ? "instanceProperties" : kind.name;
    json::Array destinationEntries;
    for (auto &entry : (kind.meta ? newMeta : destination).at("base_lists").at(destinationKind).list()) {
      json::Value row = entry;
      row.dict().erase("content");
      destinationEntries.push_back(std::move(row));
    }
    json::Array entries = transferEntries(sourceEntries.list(), incoming, destinationEntries, "NEW:" + provider);
    json::Array extras;
    for (auto &supplement : supplements)
      for (auto &extra : supplement.at("lists").list()) {
        if (extra.at("kind").str() != kind.name)
          continue;
        if (endsWith(name, "Methods")) {
          std::set<std::string> selectors;
          for (auto &e : extra.at("content").at("entries").list())
            selectors.insert(e.at("selector").str());
          for (auto *item : lists)
            for (auto &e : item->at("content").at("entries").list())
              require(!selectors.count(e.at("selector").str()), "new-category-conflicts-with-preserved-precedence");
        }
        extras.push_back(O({{"address", extra.at("address")}, {"image_index", "NEW:" + supplement.at("image").str()},
                            {"origin", "new_provider_category"}, {"image", supplement.at("image")}}));
      }
    std::vector<size_t> bases;
    for (size_t i = 0; i < entries.size(); i++)
      if (entries[i].at("origin").str() == "replacement_base")
        bases.push_back(i);
    require(bases.size() == 1 || extras.empty(), "new-category-without-replacement-base");
    if (!extras.empty())
      entries.insert(entries.begin() + static_cast<std::ptrdiff_t>(bases[0]), extras.begin(), extras.end());
    for (auto &entry : entries) {
      const std::string &origin = entry.at("origin").str();
      if (origin == "preserved_category")
        entry.dict().set("image", *source.objcImages[entry.at("image_index").u64()]);
      else if (origin == "replacement_base")
        entry.dict().set("image", provider);
    }
    json::Array incomingLists;
    for (auto *item : lists)
      incomingLists.push_back(O({{"address", hex(item->at("address").u64())}, {"content", item->at("content")}}));
    return O({{"kind", kind.name}, {"entries_in_lookup_order", std::move(entries)}, {"incoming_lists", std::move(incomingLists)}});
  }

  static json::Value layoutComparison(const json::Value &original, const json::Value &destination) {
    std::map<std::string, const json::Value *> before, after;
    for (auto &ivar : original.at("ivars").list())
      before[ivar.at("name").str()] = &ivar;
    for (auto &ivar : destination.at("ivars").list())
      after[ivar.at("name").str()] = &ivar;
    json::Array removed, added, changed;
    for (auto &[name, ivar] : before) {
      auto twin = after.find(name);
      if (twin == after.end())
        removed.push_back(name);
      else if (*ivar != *twin->second)
        changed.push_back(O({{"source", *ivar}, {"replacement", *twin->second}}));
    }
    for (auto &[name, ivar] : after)
      if (!before.count(name))
        added.push_back(name);
    return O({{"source_size", original.at("instance_size")}, {"replacement_size", destination.at("instance_size")},
              {"removed_ivars", std::move(removed)}, {"added_ivars", std::move(added)}, {"changed_ivars", std::move(changed)}});
  }

  // The replacement's superclass must be the source's by name; when it is itself replaced, with the same layout.
  json::Value superclassLayout(const json::Value &original, const json::Value &destination, const DiskObjc &reader,
                               const std::string &provider) {
    json::Value superclass = source.classInfo(parseHex(original.at("superclass").at("address")));
    json::Value reference = destination.at("superclass");
    if (!reference.find("symbol") && reference.find("address")) {
      // A superclass inside the provider, referenced by address: named by that class and owned by the provider.
      reference.dict().set("symbol", "_OBJC_CLASS_$_" + reader.classInfo(parseHex(reference.at("address"))).at("name").str());
      reference.dict().set("provider", provider);
    }
    auto *symbol = reference.find("symbol");
    require(symbol && symbol->str() == "_OBJC_CLASS_$_" + superclass.at("name").str(), "replacement-superclass-identity-differs");
    const char *basis = "unchanged cached superclass";
    auto owner = readers.find(reference.at("provider").str());
    if (owner != readers.end()) {
      require(reference.find("address") != nullptr, "internal-superclass-without-address");
      json::Value replacement = owner->second->classInfo(parseHex(reference.at("address")));
      require(replacement.at("instance_start") == superclass.at("instance_start") &&
                  replacement.at("instance_size") == superclass.at("instance_size"),
              "changed-replacement-superclass-needs-whole-graph-plan");
      basis = "replacement superclass layout matches source; whole-graph recursion still required";
    }
    return O({{"source_name", superclass.at("name")}, {"source_address", superclass.at("address")},
              {"source_instance_size", superclass.at("instance_size")}, {"source_ivars", superclass.at("ivars")},
              {"source_ivar_offset_storage", superclass.at("ivar_offset_storage")}, {"replacement_reference", reference},
              {"size_basis", basis},
              {"projected_replacement_layout", projectIvarGrowth(destination, superclass.at("instance_size").u64())}});
  }

  void planClasses() {
    for (auto &group : groups) {
      json::Value resolution = resolveAmong(providerImages, group.target, "_OBJC_CLASS_$_" + group.name);
      require(resolution.at("status").str() == "resolved", "replacement-class-missing", [&] { return group.name; });
      const std::string provider = resolution.at("provider").str();
      const DiskObjc &reader = *readers.at(provider);
      json::Value destination = reader.classInfo(reader.disk.base + parseHex(resolution.at("input_offset")));
      require(destination.at("name").str() == group.name, "replacement-class-name-mismatch");
      json::Value original = source.classInfo(parseHex(inventory[group.categories[0]].at("class_address")));
      json::Value oldMeta = source.classInfo(parseHex(original.at("isa").at("address")));
      json::Value newMeta = reader.classInfo(parseHex(destination.at("isa").at("address")));
      json::Array supplements, transfers;
      for (auto &category : supplemental)
        if (category.at("class").str() == group.name)
          supplements.push_back(category);
      for (auto &kind : KINDS) {
        json::Value transfer = transferKind(kind, group, provider, destination, newMeta, supplements);
        if (!transfer.isNull())
          transfers.push_back(std::move(transfer));
      }
      plans.push_back(O({{"class", group.name}, {"new_provider_categories", supplements}, {"source_image", group.target},
                         {"destination_provider", provider},
                         {"destination_identity", "new ObjC header-info index for " + provider}, {"source", original},
                         {"source_metaclass", oldMeta}, {"replacement", destination}, {"replacement_metaclass", newMeta},
                         {"transfers", std::move(transfers)}, {"layout_comparison", layoutComparison(original, destination)},
                         {"superclass_layout", superclassLayout(original, destination, reader, provider)}}));
    }
  }

  // References from images that stay to classes of images that are replaced.
  void scanReferences() {
    auto note = [&](const std::string &path, std::string kind, uint64_t field, uint64_t target) {
      references.push_back(O({{"image", path}, {"kind", std::move(kind)}, {"field", hex(field)}, {"target", hex(target)}}));
    };
    for (auto &image : imageSections) {
      if (targets.count(*image.path))
        continue;
      for (auto &section : image.rows) {
        bool classes = section.name == "__objc_classlist" || section.name == "__objc_nlclslist";
        if (!classes && section.name != "__objc_classrefs" && section.name != "__objc_superrefs")
          continue;
        require(section.size % 8 == 0, "objc-references-unaligned");
        for (uint64_t field = section.address; field < section.address + section.size; field += 8) {
          uint64_t value = source.ptr(field);
          if (targetClasses.count(value))
            note(*image.path, section.name, field, value);
          if (!classes)
            continue;
          const std::pair<uint64_t, const char *> candidates[] = {{value, "class"}, {source.ptr(value), "metaclass"}};
          for (auto &[candidate, role] : candidates)
            for (auto &[delta, relation] : {std::pair<uint64_t, const char *>{0, "isa"}, {8, "superclass"}}) {
              uint64_t destination = source.ptr(candidate + delta);
              if (targetClasses.count(destination))
                note(*image.path, std::string(role) + "." + relation, candidate + delta, destination);
            }
        }
      }
    }
  }

  // Each reference with the class it names and what the provider offers in its place.
  void describeReferences() {
    for (auto &ref : references) {
      uint64_t cls = parseHex(ref.at("target"));
      uint64_t ro = source.ptr(cls + 32) & ~7ull;
      std::string name = source.string(source.ptr(ro + 24));
      Span head = source.read(ro, 12);
      bool meta = head.u32(0) & 1;
      const std::string &image = *targetClasses.at(cls);
      json::Value resolution = resolveAmong(providerImages, image, (meta ? "_OBJC_METACLASS_$_" : "_OBJC_CLASS_$_") + name);
      json::Object &row = ref.dict();
      row.set("class", name), row.set("source_image", image), row.set("metaclass", meta);
      row.set("source_instance_start", head.u32(4)), row.set("source_instance_size", head.u32(8));
      row.set("replacement_export", resolution);
      if (resolution.at("status").str() == "resolved") {
        const DiskObjc &reader = *readers.at(resolution.at("provider").str());
        uint64_t destination = reader.disk.base + parseHex(resolution.at("input_offset"));
        uint64_t destinationRo = reader.ptr(destination + 32) & ~7ull;
        require(reader.string(reader.ptr(destinationRo + 24)) == name, "external-replacement-class-name-mismatch");
        row.set("replacement_metadata", O({{"address", hex(destination)}, {"instance_start", reader.word(destinationRo + 4)},
                                           {"instance_size", reader.word(destinationRo + 8)}}));
      }
      const std::string &kind = row.at("kind").str();
      if (kind == "class.superclass" || kind == "metaclass.superclass") {
        uint64_t child = parseHex(row.at("field")) - 8;
        uint64_t childRo = source.ptr(child + 32) & ~7ull;
        row.set("subclass", O({{"address", hex(child)}, {"name", source.string(source.ptr(childRo + 24))},
                               {"instance_start", source.word(childRo + 4)}, {"instance_size", source.word(childRo + 8)}}));
      }
    }
  }

  // Three Metal classes whose private ivars the HD 4000 stack reaches into: recorded for every Metal provider.
  void auditMetalIvars() {
    static const std::pair<const char *, std::vector<const char *>> requested[] = {
        {"_MTLCommandBuffer", {"_privateData", "_privateDataOffset", "_requiresBindingLogState"}},
        {"_MTLCommandQueue", {"_privateDataTable"}},
        {"_MTL4CommandBuffer", {"_labelTraceID"}}};
    for (auto &provider : providers) {
      const std::string &path = provider.image->canonical;
      if (path.find("/Metal.framework/") == std::string::npos)
        continue;
      const DiskObjc &reader = *readers.at(path);
      std::map<std::string, uint64_t> classes;
      for (auto &section : reader.disk.sections)
        if (section.name == "__objc_classlist")
          for (uint64_t field = section.address; field < section.address + section.size; field += 8) {
            uint64_t cls = reader.ptr(field);
            classes[reader.string(reader.ptr((reader.ptr(cls + 32) & ~7ull) + 24))] = cls;
          }
      for (auto &[name, fields] : requested) {
        auto known = classes.find(name);
        json::Value found = known == classes.end() ? json::Value() : reader.classInfo(known->second);
        json::Object wanted;
        for (const char *field : fields) {
          json::Value ivar;
          if (!found.isNull())
            for (auto &row : found.at("ivars").list())
              if (ivar.isNull() && row.at("name").str() == field)
                ivar = row;
          wanted.set(field, ivar);
        }
        ivarAudit.push_back(O({{"provider", path}, {"class", name}, {"classlist_count", classes.size()},
                               {"class_metadata", found}, {"requested_fields", std::move(wanted)}}));
      }
    }
  }

  json::Value document() {
    return O({
        {"schema", 1},
        {"ivar_audit", ivarAudit},
        {"new_provider_categories", supplemental},
        {"status", "checked symbolic transfer plan; writer and runtime acceptance not checked here"},
        {"categories_scanned", scanned},
        {"incoming", inventory},
        {"class_plans", plans},
        {"external_class_references", references},
        {"target_class_and_metaclass_count", targetClasses.size()},
        {"source_objc_header_count", source.objcImages.size()},
        {"reference_scan_scope", "External classrefs/superrefs and isa/superclass fields in classlist/nlclslist; export patch tables, Swift and PBL references require separate integration."},
        {"required_writer_gates",
         json::Array{
             "Relocate replacement classes, metaclasses, class_ro, ivars, methods, properties and protocols; bind their imports.",
             "Retarget each category.cls to the resolved replacement class; preserve category pointers and external list implementations.",
             "Emit one tagged relative list-list per affected class/kind, in entries_in_lookup_order; remap every image index through the final ObjC header-info table.",
             "Set coherent image/category preoptimized flags and retain attached-list recognition; prove no duplicate runtime attachment.",
             "Retarget external class/superclass/isa/classrefs/superrefs and class export/patch uses; regenerate class/protocol lookup tables.",
             "Unique replacement selectors against final selector table; rebuild/sort method lists and encode direct selector-base offsets correctly.",
             "Audit Swift ObjC class references/conformance/prespecialization and regenerate affected prebuilt loader ObjC fixups.",
             "Rebuild any affected IMP caches and slide chains; preserve all required pre-rendered caches.",
             "Prove source category implementation compatibility with replacement instance layout and methods before publishing a cache."}},
    });
  }
};

} // namespace

json::Value objcTransfer(const Family &family, const std::vector<ProviderInput> &providers, const std::set<std::string> &targets) {
  Transfer transfer(family, providers, targets);
  transfer.readSections();
  transfer.scanCategories();
  transfer.scanProviderCategories();
  transfer.planClasses();
  transfer.scanReferences();
  transfer.auditMetalIvars();
  transfer.describeReferences();
  return transfer.document();
}

} // namespace prepare
