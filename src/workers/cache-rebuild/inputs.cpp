#include "dyld_cache_format.h"
#include "hao_worker.h"
#include "intake.h"
#include "llvm/ADT/StringExtras.h"
#include "llvm/Support/FormatVariadic.h"
#include <CoreFoundation/CoreFoundation.h>
#include <algorithm>
#include <atomic>
#include <cstring>
#include <future>
#include <libkern/OSByteOrder.h>
#include <mach-o/fat.h>
#include <mach-o/loader.h>
#include <regex>
#include <set>

namespace intake {
namespace {
constexpr char base[] = "dyld_shared_cache_x86_64";
constexpr char versionPath[] =
    "/System/Library/CoreServices/SystemVersion.plist";
static_assert(offsetof(dyld_cache_header, imagesCount) == 452 &&
              sizeof(dyld_subcache_entry) == 56);

template <class T>
T take(llvm::ArrayRef<uint8_t> data, size_t at, const fs::path &path) {
  require(at <= data.size() && sizeof(T) <= data.size() - at, "header-range",
          path);
  T value;
  std::memcpy(&value, data.data() + at, sizeof(T));
  return value;
}
std::string stringAt(llvm::ArrayRef<uint8_t> data, size_t at,
                     const fs::path &path) {
  require(at < data.size(), "string-range", path);
  auto start = reinterpret_cast<const char *>(data.data() + at);
  const char *end =
      static_cast<const char *>(std::memchr(start, 0, data.size() - at));
  require(end && json::isUTF8(llvm::StringRef(start, end - start)),
          "invalid-string", path);
  return std::string(start, end);
}
void slice(File &file) {
  auto header = file.read(0, sizeof(fat_header));
  uint32_t magic = take<uint32_t>(header, 0, file.path);
  if (magic == MH_MAGIC_64) {
    file.sliceSize = file.size;
    return;
  }
  require(magic == FAT_CIGAM || magic == FAT_CIGAM_64, "universal-magic",
          file.path);
  bool wide = magic == FAT_CIGAM_64;
  auto count = OSSwapBigToHostInt32(take<uint32_t>(header, 4, file.path));
  require(count && count <= 64, "slice-count", file.path);
  size_t stride = wide ? sizeof(fat_arch_64) : sizeof(fat_arch);
  auto rows = file.read(sizeof(fat_header), count * stride);
  std::vector<std::pair<uint64_t, uint64_t>> spans;
  for (unsigned i = 0; i < count; ++i) {
    size_t at = i * stride;
    auto u32 = [&](size_t p) {
      return OSSwapBigToHostInt32(take<uint32_t>(rows, at + p, file.path));
    };
    auto u64 = [&](size_t p) {
      return OSSwapBigToHostInt64(take<uint64_t>(rows, at + p, file.path));
    };
    uint64_t off = wide ? u64(8) : u32(8), len = wide ? u64(16) : u32(12);
    auto alignment = u32(wide ? 24 : 16);
    require((!wide || u32(28) == 0) && alignment <= 30 &&
                off % (uint64_t(1) << alignment) == 0 &&
                off >= sizeof(fat_header) + rows.size() &&
                len >= sizeof(mach_header_64) && off <= file.size &&
                len <= file.size - off,
            "slice-range", file.path);
    for (auto [other, end] : spans)
      require(off >= end || other >= off + len, "slice-overlap", file.path);
    spans.emplace_back(off, off + len);
    if (u32(0) == CPU_TYPE_X86_64 && u32(4) == CPU_SUBTYPE_X86_64_ALL) {
      require(!file.sliceSize, "duplicate-x86-slice", file.path);
      file.sliceOffset = off;
      file.sliceSize = len;
    }
  }
  require(file.sliceSize, "missing-x86-slice", file.path);
}
struct Mach {
  File *file;
  std::string name, install;
  uint32_t kind;
  json::Object record() const {
    auto o = file->record();
    o["canonical_path"] = name;
    o["install_name"] = install;
    o["slice_offset"] = file->sliceOffset;
    o["slice_size"] = file->sliceSize;
    o["slice_sha256"] = file->sliceSha;
    o["filetype"] = kind;
    o["normalization"] = nullptr;
    if (name != install)
      o["normalization"] = json::Object{{"source_install_name", install},
                                        {"canonical_install_name", name}};
    return o;
  }
};
Mach inspect(File &file, const std::string &name, bool dyld = false) {
  slice(file);
  auto h = take<mach_header_64>(
      file.read(file.sliceOffset, sizeof(mach_header_64)), 0, file.path);
  require(h.magic == MH_MAGIC_64 && h.cputype == CPU_TYPE_X86_64 &&
              h.cpusubtype == CPU_SUBTYPE_X86_64_ALL && !h.reserved &&
              (dyld ? h.filetype == MH_DYLINKER
                    : (h.filetype == MH_DYLIB || h.filetype == MH_BUNDLE)),
          "mach-header", file.path);
  require(h.sizeofcmds <= file.sliceSize - sizeof(h) &&
              h.ncmds <= h.sizeofcmds / sizeof(load_command),
          "load-command-range", file.path);
  uint64_t pos = sizeof(h), end = pos + h.sizeofcmds;
  std::string install;
  for (unsigned i = 0; i < h.ncmds; ++i) {
    require(end - pos >= sizeof(load_command), "load-command-range", file.path);
    auto c = take<load_command>(
        file.read(file.sliceOffset + pos, sizeof(load_command)), 0, file.path);
    require(c.cmdsize >= sizeof(c) && c.cmdsize % 8 == 0 &&
                c.cmdsize <= end - pos,
            "load-command-size", file.path);
    if (c.cmd == LC_ID_DYLIB) {
      require(install.empty() && c.cmdsize >= sizeof(dylib_command),
              "install-name-count", file.path);
      auto cmd = take<dylib_command>(
          file.read(file.sliceOffset + pos, sizeof(dylib_command)), 0,
          file.path);
      require(cmd.dylib.name.offset >= sizeof(cmd) &&
                  cmd.dylib.name.offset < c.cmdsize,
              "install-name-offset", file.path);
      // Darwin paths cannot exceed PATH_MAX; a command may contain additional
      // padding.
      auto bytes = file.read(
          file.sliceOffset + pos + cmd.dylib.name.offset,
          std::min<uint32_t>(PATH_MAX, c.cmdsize - cmd.dylib.name.offset));
      install = stringAt(bytes, 0, file.path);
      require(!install.empty(), "empty-install-name", file.path);
    }
    pos += c.cmdsize;
  }
  require(pos == end && ((h.filetype == MH_DYLIB) == !install.empty()),
          "install-name-count", file.path);
  return {&file, name, install.empty() ? name : install, h.filetype};
}
struct Family {
  std::vector<File *> files;
  std::string uuid;
  uint32_t images, cacheFiles;
  json::Object record(const std::string &build) const {
    json::Array rows;
    for (auto *f : files)
      rows.push_back(f->record());
    return json::Object{{"schema", 1},
                        {"build", build},
                        {"main", files.front()->path.string()},
                        {"files", std::move(rows)},
                        {"images", images},
                        {"cache_files", cacheFiles},
                        {"main_uuid", uuid},
                        {"architecture", "x86_64"}};
  }
};
File &add(Files &files, const fs::path &path) {
  files.push_back(std::make_unique<File>(path));
  return *files.back();
}
File &addRooted(Files &files, const fs::path &root, const std::string &name) {
  auto &f = add(files, rooted(root, name));
  require(within(f.path, root), "source-outside-view", f.logical);
  return f;
}
Family cache(const fs::path &root, Files &files) {
  Family result;
  auto member = [&](const std::string &suffix) -> File & {
    auto &f = addRooted(files, root,
                        std::string("/System/Library/dyld/") + base + suffix);
    result.files.push_back(&f);
    return f;
  };
  File &main = member("");
  auto header = main.read(0, 552);
  require(!memcmp(header.data(), "dyld_v1  x86_64", 16), "cache-architecture",
          main.path);
  auto field = [&](size_t p) { return take<uint32_t>(header, p, main.path); };
  auto count = field(offsetof(dyld_cache_header, subCacheArrayCount));
  auto table = field(offsetof(dyld_cache_header, subCacheArrayOffset));
  auto images = field(offsetof(dyld_cache_header, imagesOffset));
  result.images = field(offsetof(dyld_cache_header, imagesCount));
  result.cacheFiles = count + 1;
  require(count && count < 128 && result.images && result.images < 65536 &&
              table >= 552 && images >= 552 && images <= main.size &&
              uint64_t(result.images) * sizeof(dyld_cache_image_info) <=
                  main.size - images,
          "cache-inventory", main.path);
  auto children = main.read(table, sizeof(dyld_subcache_entry) * count);
  result.uuid = llvm::toHex(llvm::ArrayRef<uint8_t>(header).slice(
                                offsetof(dyld_cache_header, uuid), 16),
                            true);
  std::set<std::string> names{base};
  for (unsigned i = 0; i < count; ++i) {
    auto row = take<dyld_subcache_entry>(
        children, i * sizeof(dyld_subcache_entry), main.path);
    auto suffix =
        stringAt(llvm::ArrayRef<uint8_t>(
                     reinterpret_cast<const uint8_t *>(row.fileSuffix),
                     sizeof(row.fileSuffix)),
                 0, main.path);
    char expected[8];
    snprintf(expected, sizeof(expected), ".%02u", i + 1);
    require(suffix == expected && suffix.size() == 3, "subcache-suffix",
            main.path);
    auto &child = member(suffix);
    auto h = child.read(0, 104);
    require(
        !memcmp(h.data(), header.data(), 16) &&
            !memcmp(h.data() + offsetof(dyld_cache_header, uuid), row.uuid, 16),
        "subcache-identity", child.path);
    names.insert(base + suffix);
  }
  for (std::string suffix : {".atlas", ".map"}) {
    member(suffix);
    names.insert(base + suffix);
  }
  // Compare names only in the specified source family's own directory.
  std::set<std::string> observed;
  for (const auto &entry : fs::directory_iterator(main.path.parent_path())) {
    auto n = entry.path().filename().string();
    if (llvm::StringRef(n).startswith(base))
      observed.insert(n);
  }
  require(names == observed, "family-members", main.path);
  return result;
}
std::string text(File &f) {
  require(f.size <= 32u * 1024 * 1024, "input-document-size", f.path);
  auto data = f.read(0, f.size);
  return {data.begin(), data.end()};
}
std::optional<std::string> cfString(CFDictionaryRef dict, CFStringRef key,
                                    const fs::path &path) {
  auto *value = static_cast<CFStringRef>(CFDictionaryGetValue(dict, key));
  if (!value)
    return std::nullopt;
  require(CFGetTypeID(value) == CFStringGetTypeID(), "plist-string", path);
  const auto length = CFStringGetLength(value);
  const auto capacity =
      CFStringGetMaximumSizeForEncoding(length, kCFStringEncodingUTF8);
  require(capacity >= 0, "plist-string", path);
  std::string out(capacity, '\0');
  CFIndex used = 0;
  auto converted = CFStringGetBytes(
      value, CFRangeMake(0, length), kCFStringEncodingUTF8, 0, false,
      reinterpret_cast<UInt8 *>(out.data()), capacity, &used);
  require(converted == length, "plist-string", path);
  out.resize(used);
  require(out.find('\0') == std::string::npos, "plist-string", path);
  return out;
}
struct Version {
  File *file;
  std::string build;
  std::optional<std::string> version;
  json::Object record() const {
    auto o = file->record();
    o["product_build"] = build;
    if (!version)
      o["product_version"] = nullptr;
    else
      o["product_version"] = *version;
    return o;
  }
};
Version version(File &f, const std::string &build) {
  auto data = text(f);
  auto d =
      CFDataCreate(kCFAllocatorDefault,
                   reinterpret_cast<const UInt8 *>(data.data()), data.size());
  require(d, "plist-data", f.path);
  auto v = CFPropertyListCreateWithData(
      kCFAllocatorDefault, d, kCFPropertyListImmutable, nullptr, nullptr);
  CFRelease(d);
  std::unique_ptr<const void, decltype(&CFRelease)> owner(v, &CFRelease);
  require(v && CFGetTypeID(v) == CFDictionaryGetTypeID(), "invalid-plist",
          f.path);
  auto dict = static_cast<CFDictionaryRef>(v);
  auto b = cfString(dict, CFSTR("ProductBuildVersion"), f.path);
  require(b == build, "product-build", f.path);
  return {&f, *b, cfString(dict, CFSTR("ProductVersion"), f.path)};
}
} // namespace

void selectIntelSlice(File &file) { slice(file); }

std::map<std::string, std::string> readInputs(const Request &r) {
  require(std::regex_match(r.build, std::regex("[0-9]{2}[A-Z][0-9]+[a-z]?")),
          "build-id");
  auto os = fs::canonical(r.os), sys = fs::canonical(r.system),
       out = fs::canonical(hao_out());
  require(fs::is_directory(sys) && fs::is_directory(os) && os != sys &&
              !within(out, sys) && !within(out, os),
          "view-roots", out);
  Files files;
  auto family = cache(os, files);
  auto &selection = add(files, r.selection);
  auto profile = parseJson(text(selection), selection.path);
  auto &dict = object(profile, selection.path);
  auto *providers = dict.getObject("providers");
  require(providers, "provider-selection", selection.path);
  require(!providers->get("cache_main"), "reserved-provider-key",
          selection.path);
  auto *sources = dict.getObject("sources");
  require(!dict.get("sources") || sources, "provider-sources", selection.path);
  if (sources)
    for (const auto &source : *sources)
      require(providers->get(source.first), "unselected-source",
              selection.path);
  std::map<std::string, Mach> machos;
  std::map<std::string, std::string> pinned;
  std::set<fs::path> paths;
  for (const auto &entry : *providers) {
    const auto key = entry.first.str();
    auto name = field(*providers, key, selection.path);
    const auto *source = sources ? sources->get(key) : nullptr;
    fs::path path;
    if (source) {
      const auto &spec = object(*source, selection.path);
      path = field(spec, "path", selection.path);
      pinned[key] = field(spec, "sha256", selection.path);
    }
    fs::path installPath(name);
    require(installPath.is_absolute() &&
                std::find(installPath.begin(), installPath.end(), "..") ==
                    installPath.end(),
            "virtual-path", installPath);
    auto &f = source ? add(files, path) : addRooted(files, sys, name);
    require(paths.insert(f.path).second, "provider-alias", f.path);
    machos.emplace(key, inspect(f, name));
  }
  auto loader =
      inspect(addRooted(files, sys, "/usr/lib/dyld"), "/usr/lib/dyld", true);
  auto system = version(addRooted(files, sys, versionPath), r.build);
  File *identity = nullptr;
  std::optional<Version> original;
  if (!r.identity.empty())
    identity = &add(files, r.identity);
  if (!identity || fs::exists(os / fs::path(versionPath).relative_path()))
    original = version(addRooted(files, os, versionPath), r.build);
  File &exe = add(files, r.executable);
  uint64_t total = 0;
  for (const auto &f : files) {
    require(f->size <= uint64_t(INT64_MAX) - total, "inventory-size", f->path);
    total += f->size;
  }
  hao_total(total);
  std::atomic<size_t> next{0};
  std::atomic<bool> failed{false};
  auto hashNext = [&] {
    try {
      while (!failed) {
        auto i = next++;
        if (i >= files.size())
          return;
        hao_item(files[i]->path.filename().c_str());
        files[i]->hash();
      }
    } catch (...) {
      failed = true;
      throw;
    }
  };
  std::vector<std::future<void>> readers;
  for (unsigned i = 1; i < r.threads; ++i)
    readers.push_back(std::async(std::launch::async, hashNext));
  hashNext();
  for (auto &reader : readers)
    reader.get();
  for (const auto &f : files)
    f->verify();
  json::Object evidence;
  if (identity) {
    require(identity->sha == r.identitySha, "pristine-manifest-hash",
            identity->path);
    auto value = parseJson(text(*identity), identity->path);
    auto &doc = object(value, identity->path);
    auto *rows = doc.getArray("files");
    require(doc.getInteger("schema").getValueOr(-1) == 1 &&
                doc.getString("build").getValueOr("") == r.build && rows &&
                rows->size() == family.files.size(),
            "pristine-inventory", identity->path);
    std::map<fs::path, const File *> remaining;
    for (auto *f : family.files)
      remaining.emplace(f->path, f);
    for (const auto &row : *rows) {
      const auto &o = object(row, identity->path);
      auto p = fs::canonical(field(o, "path", identity->path));
      auto it = remaining.find(p);
      require(it != remaining.end() &&
                  o.getInteger("size").getValueOr(-1) ==
                      int64_t(it->second->size) &&
                  o.getString("sha256").getValueOr("") == it->second->sha,
              "pristine-file", p);
      remaining.erase(it);
    }
    evidence = identity->record();
    evidence["product_build"] = r.build;
    evidence["evidence_kind"] =
        "externally pinned complete pristine family manifest";
  } else
    evidence = original->record();
  json::Object inputs, origins, normalized;
  for (const auto &[key, m] : machos) {
    if (pinned.count(key))
      require(m.file->sha == pinned[key], "provider-source-hash", m.file->path);
    inputs[key] = m.record();
    origins[key] =
        json::Object{{"origin", pinned.count(key) ? "file" : "system"},
                     {"install_path", m.name},
                     {"path", m.file->path.string()},
                     {"sha256", m.file->sha}};
    if (m.name != m.install)
      normalized[key] = m.install;
  }
  inputs["cache_main"] = family.files.front()->record();
  json::Object provider{{"schema", 1},
                        {"build", r.build},
                        {"providers", *dict.get("providers")},
                        {"inputs", std::move(inputs)},
                        {"expected_install_names", std::move(normalized)},
                        {"provider_profile", profile}};
  json::Object provenance{
      {"schema", 1},
      {"kind", "dyld-cache-build/run-inputs"},
      {"build", r.build},
      {"pristine_os", os.string()},
      {"patched_system", sys.string()},
      {"build_evidence", json::Object{{"pristine_os", std::move(evidence)},
                                      {"patched_system", system.record()}}},
      {"provider_count", int64_t(machos.size())},
      {"provider_sources", std::move(origins)},
      {"target_dyld", loader.record()},
      {"source_module", exe.record()},
      {"certification_complete", false},
      {"program_root_inventory_complete", false},
      {"scope", "input identity and provenance only; all producer/certifier "
                "gates still required"},
      {"provider_profile", profile}};
  auto serialize = [](json::Value v) {
    return llvm::formatv("{0:2}\n", std::move(v)).str();
  };
  for (const auto &f : files)
    f->verify();
  return {{"capture-manifest.json", serialize(family.record(r.build))},
          {"provider-inputs.json", serialize(std::move(provider))},
          {"run-provenance.json", serialize(std::move(provenance))}};
}
} // namespace intake
