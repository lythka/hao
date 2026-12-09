#include "dependencies.h"
#include "hao_worker.h"
#include "llvm/Support/FormatVariadic.h"
#include <cstring>
#include <mach-o/loader.h>

namespace intake {
namespace {
template <class T> T word(llvm::ArrayRef<uint8_t> b, size_t off) {
  require(off <= b.size() && sizeof(T) <= b.size() - off,
          "program-command-extent");
  T v;
  memcpy(&v, b.data() + off, sizeof(T));
  return v;
}
std::string name(llvm::ArrayRef<uint8_t> b, uint32_t off) {
  require(off < b.size(), "program-command-name");
  auto *first = reinterpret_cast<const char *>(b.data() + off);
  auto *last = static_cast<const char *>(memchr(first, 0, b.size() - off));
  require(last && json::isUTF8(llvm::StringRef(first, last - first)),
          "program-command-name");
  return std::string(first, last);
}
json::Array dependencies(File &f) {
  selectIntelSlice(f);
  auto h =
      word<mach_header_64>(f.read(f.sliceOffset, sizeof(mach_header_64)), 0);
  require(h.magic == MH_MAGIC_64 && h.cputype == CPU_TYPE_X86_64 &&
              h.cpusubtype == CPU_SUBTYPE_X86_64_ALL &&
              (h.filetype == MH_EXECUTE || h.filetype == MH_DYLIB ||
               h.filetype == MH_BUNDLE),
          "program-command-image", f.path);
  require(f.sliceSize >= sizeof(h) && h.sizeofcmds <= f.sliceSize - sizeof(h) &&
              h.ncmds <= h.sizeofcmds / 8,
          "program-command-extent", f.path);
  auto bytes = f.read(f.sliceOffset + sizeof(h), h.sizeofcmds);
  size_t pos = 0;
  json::Array deps, rpaths;
  for (uint32_t i = 0; i < h.ncmds; ++i) {
    auto cmd = word<load_command>(bytes, pos);
    require(cmd.cmdsize >= 8 && cmd.cmdsize % 8 == 0 &&
                cmd.cmdsize <= bytes.size() - pos,
            "program-command-width", f.path);
    auto b = llvm::ArrayRef<uint8_t>(bytes).slice(pos, cmd.cmdsize);
    pos += cmd.cmdsize;
    switch (cmd.cmd) {
    case LC_RPATH:
      rpaths.push_back(name(b, word<uint32_t>(b, 8)));
      break;
    case LC_LOAD_DYLIB:
    case LC_LOAD_WEAK_DYLIB:
    case LC_REEXPORT_DYLIB:
    case LC_LOAD_UPWARD_DYLIB:
    case LC_LAZY_LOAD_DYLIB: {
      auto load = word<dylib_command>(b, 0);
      auto off = load.dylib.name.offset;
      bool weak = cmd.cmd == LC_LOAD_WEAK_DYLIB,
           reexport = cmd.cmd == LC_REEXPORT_DYLIB;
      if (load.dylib.timestamp == 0x1a741800) {
        auto flags = word<uint32_t>(b, 24);
        require(off == 28 && !(flags & ~15u), "program-dylib-flags", f.path);
        weak = flags & 1;
        reexport = flags & 2;
      }
      deps.push_back(json::Array{name(b, off), weak && !reexport});
      break;
    }
    }
  }
  require(pos == bytes.size(), "program-command-extent", f.path);
  f.verify();
  json::Array out;
  out.push_back(std::move(deps));
  out.push_back(std::move(rpaths));
  return out;
}
} // namespace
std::map<std::string, std::string>
programDependencies(const fs::path &manifest, const std::string &expected) {
  File f(manifest);
  require(f.size <= 64ULL << 20, "program-manifest-size", manifest);
  auto b = f.read(0, f.size);
  f.verify();
  require(digest(b) == expected, "program-manifest-changed", manifest);
  auto v = parseJson(
      llvm::StringRef(reinterpret_cast<const char *>(b.data()), b.size()),
      manifest);
  auto &paths = object(v, manifest);
  json::Object out;
  hao_total(paths.size());
  for (const auto &entry : paths) {
    running();
    auto path = entry.second.getAsString();
    require(bool(path), "program-input-path");
    File source(path->str(), cache::InputUse::programView);
    out[entry.first.str()] = dependencies(source);
    hao_add(1);
  }
  return {{"dependencies.json",
           llvm::formatv("{0}\n", json::Value(std::move(out))).str()}};
}
} // namespace intake
