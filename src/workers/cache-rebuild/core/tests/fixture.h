// A made-up cache family and a made-up provider library, small enough to read in a hex dump. No Apple bytes.
#pragma once
#include "../sign.h"
#include <cstring>
#include <fstream>
#include <string>
#include <vector>

namespace fixture {

const uint64_t BASE = 0x7ff800000000ull;

struct Bytes {
  std::vector<uint8_t> b;
  explicit Bytes(size_t n = 0) : b(n) {}
  void grow(size_t n) {
    if (b.size() < n)
      b.resize(n);
  }
  void u32(size_t at, uint32_t v) { grow(at + 4), std::memcpy(&b[at], &v, 4); }
  void u64(size_t at, uint64_t v) { grow(at + 8), std::memcpy(&b[at], &v, 8); }
  void u16(size_t at, uint16_t v) { grow(at + 2), std::memcpy(&b[at], &v, 2); }
  void raw(size_t at, const void *p, size_t n) { grow(at + n), std::memcpy(&b[at], p, n); }
  void text(size_t at, const std::string &s) { raw(at, s.c_str(), s.size() + 1); }
  size_t size() const { return b.size(); }
};

inline void uleb(std::vector<uint8_t> &out, uint64_t v) {
  do {
    uint8_t byte = v & 127;
    v >>= 7;
    out.push_back(byte | (v ? 128 : 0));
  } while (v);
}

// A trie with one edge per whole name (no name may begin with an earlier one), each node with its payload. With a
// PREFIX the root has the one edge PREFIX and the names hang below it. Child offsets are two-byte ULEBs.
inline std::vector<uint8_t> trie(const std::vector<std::pair<std::string, std::vector<uint8_t>>> &rows,
                                 const std::string &prefix = "") {
  std::vector<uint8_t> out;
  auto offset = [&](size_t at) {
    out.push_back(static_cast<uint8_t>((at & 127) | 128));
    out.push_back(static_cast<uint8_t>(at >> 7));
  };
  if (!prefix.empty()) {
    out = {0, 1};
    out.insert(out.end(), prefix.begin(), prefix.end());
    out.push_back(0);
    offset(out.size() + 2);
  }
  size_t start = out.size(), rootSize = 2;
  for (auto &r : rows)
    rootSize += r.first.size() + 1 + 2;
  out.push_back(0);
  out.push_back(static_cast<uint8_t>(rows.size()));
  std::vector<uint8_t> nodes;
  for (auto &r : rows) {
    out.insert(out.end(), r.first.begin(), r.first.end());
    out.push_back(0);
    offset(start + rootSize + nodes.size());
    uleb(nodes, r.second.size());
    nodes.insert(nodes.end(), r.second.begin(), r.second.end());
    nodes.push_back(0);
  }
  out.insert(out.end(), nodes.begin(), nodes.end());
  return out;
}

inline std::vector<uint8_t> exportTerminal(uint64_t flags, uint64_t value) {
  std::vector<uint8_t> t;
  uleb(t, flags);
  uleb(t, value);
  return t;
}

inline std::vector<uint8_t> pathTerminal(uint64_t index) {
  std::vector<uint8_t> t;
  uleb(t, index);
  return t;
}

struct CommandWriter {
  Bytes &out;
  size_t at;
  uint32_t count = 0;
  void segment(const char *name, uint64_t vm, uint64_t vmsize, uint64_t off, uint64_t filesize, uint32_t maximum,
               uint32_t initial, const std::vector<std::tuple<const char *, uint64_t, uint64_t, uint32_t, uint32_t>> &sections = {}) {
    size_t size = 72 + 80 * sections.size();
    out.u32(at, 0x19), out.u32(at + 4, static_cast<uint32_t>(size));
    out.raw(at + 8, name, strlen(name));
    out.u64(at + 24, vm), out.u64(at + 32, vmsize), out.u64(at + 40, off), out.u64(at + 48, filesize);
    out.u32(at + 56, maximum), out.u32(at + 60, initial), out.u32(at + 64, static_cast<uint32_t>(sections.size()));
    out.u32(at + 68, 0);
    size_t row = at + 72;
    for (auto &[sect, address, length, offset, flags] : sections) {
      out.raw(row, sect, strlen(sect)), out.raw(row + 16, name, strlen(name));
      out.u64(row + 32, address), out.u64(row + 40, length), out.u32(row + 48, offset), out.u32(row + 64, flags);
      out.grow(row + 80);
      row += 80;
    }
    at += size, count++;
  }
  void dylib(uint32_t cmd, const std::string &name) {
    size_t size = (24 + name.size() + 1 + 7) & ~size_t(7);
    out.u32(at, cmd), out.u32(at + 4, static_cast<uint32_t>(size)), out.u32(at + 8, 24), out.u32(at + 12, 2);
    out.text(at + 24, name);
    out.grow(at + size);
    at += size, count++;
  }
  void linkedit(uint32_t cmd, uint32_t off, uint32_t size) {
    out.u32(at, cmd), out.u32(at + 4, 16), out.u32(at + 8, off), out.u32(at + 12, size);
    at += 16, count++;
  }
  void finish(size_t header, uint32_t filetype) {
    out.u32(header, 0xfeedfacf), out.u32(header + 4, 0x1000007), out.u32(header + 8, 3), out.u32(header + 12, filetype);
    out.u32(header + 16, count), out.u32(header + 20, static_cast<uint32_t>(at - header - 32));
    out.u32(header + 24, 0x85), out.u32(header + 28, 0);
  }
};

// Signs CODE (whose header names the signature's place) as dyld's builder does and appends the signature.
inline void sign(Bytes &code, const std::string &identifier, uint64_t textSize) {
  uint64_t limit = code.size();
  auto geometry = cache::signatureGeometry(limit, identifier);
  code.u64(40, limit), code.u64(48, geometry.size);
  std::memset(&code.b[88], 0, 16);
  auto hashes = [&] {
    std::vector<cache::PageHash> h;
    for (uint64_t at = 0; at < limit; at += 4096)
      h.push_back(cache::Sha256::of(cache::Span(&code.b[at], 4096)));
    return h;
  };
  auto uuid = cache::uuidFromDirectory(cache::signatureBlob(hashes(), limit, identifier, textSize));
  std::memcpy(&code.b[88], uuid.data(), 16);
  std::string blob = cache::signatureBlob(hashes(), limit, identifier, textSize);
  code.raw(limit, blob.data(), blob.size());
}

struct MappingSpec {
  uint64_t address, size, offset;
  uint32_t maximum, initial;
  uint64_t slideOffset = 0, slideSize = 0;
};

inline void header(Bytes &f, const std::vector<MappingSpec> &maps) {
  f.raw(0, "dyld_v1  x86_64\0", 16);
  f.u32(16, 568), f.u32(20, static_cast<uint32_t>(maps.size()));
  uint32_t slides = 568 + 32 * static_cast<uint32_t>(maps.size());
  f.u32(312, slides), f.u32(316, static_cast<uint32_t>(maps.size()));
  for (size_t i = 0; i < maps.size(); i++) {
    auto &m = maps[i];
    size_t at = 568 + 32 * i;
    f.u64(at, m.address), f.u64(at + 8, m.size), f.u64(at + 16, m.offset), f.u32(at + 24, m.maximum), f.u32(at + 28, m.initial);
    at = slides + 56 * i;
    f.u64(at, m.address), f.u64(at + 8, m.size), f.u64(at + 16, m.offset), f.u64(at + 24, m.slideOffset);
    f.u64(at + 32, m.slideSize), f.u64(at + 40, 0), f.u32(at + 48, m.maximum), f.u32(at + 52, m.initial);
  }
  f.u64(224, maps[0].address), f.u64(232, 0x100000000ull), f.u64(240, 0x1000000ull);
}

inline void save(const std::string &path, const Bytes &f) {
  std::ofstream(path, std::ios::binary).write(reinterpret_cast<const char *>(f.b.data()), static_cast<std::streamsize>(f.b.size()));
}

// The family: main (TEXT, DATA with one slide chain, LINKEDIT) holding /usr/lib/libmain.dylib and one subcache
// holding /usr/lib/libdep.dylib; an alias /usr/lib/libalias.dylib names image 1.
inline void family(const std::string &directory, Bytes *mainOut = nullptr) {
  // Subcache .01: TEXT at BASE+0x10000 (2 pages + header page), LINKEDIT.
  Bytes sub(0x4000);
  {
    uint64_t text = BASE + 0x10000, link = BASE + 0x13000;
    header(sub, {{text, 0x3000, 0, 5, 5}, {link, 0x1000, 0x3000, 1, 1}});
    auto exports = trie({{"_puts", exportTerminal(0, 0x100)}, {"_open", exportTerminal(0, 0x200)}});
    sub.raw(0x3100, exports.data(), exports.size());
    CommandWriter c{sub, 0x1000 + 32};
    c.segment("__TEXT", text + 0x1000, 0x2000, 0x1000, 0x2000, 5, 5, {{"__text", text + 0x1100, 0x200, 0x1100, 0x80000400}});
    c.segment("__LINKEDIT", link, 0x1000, 0x3000, 0x1000, 1, 1);
    c.dylib(0xd, "/usr/lib/libdep.dylib");
    c.linkedit(0x80000033, 0x3100, static_cast<uint32_t>(exports.size()));
    c.finish(0x1000, 6);
    sign(sub, "com.example.fixture.01", 0x3000);
  }
  Bytes main(0x7000);
  {
    uint64_t text = BASE, data = BASE + 0x4000, link = BASE + 0x6000;
    // DATA: two pages; page 0 has a chain of two pointers (at 0x10 and 0x30), page 1 none.
    std::vector<MappingSpec> maps{{text, 0x4000, 0, 5, 5}, {data, 0x2000, 0x4000, 3, 3, 0x6400, 44}, {link, 0x1000, 0x6000, 1, 1}};
    header(main, maps);
    size_t images = 832, imageText = images + 64, subcaches = imageText + 64, strings = subcaches + 56;
    main.u32(448, static_cast<uint32_t>(images)), main.u32(452, 2);
    main.u64(136, imageText), main.u64(144, 2);
    main.u32(392, static_cast<uint32_t>(subcaches)), main.u32(396, 1);
    const char *paths[2] = {"/usr/lib/libmain.dylib", "/usr/lib/libdep.dylib"};
    uint64_t headers[2] = {BASE + 0x1000, BASE + 0x11000};
    for (int i = 0; i < 2; i++) {
      main.u64(images + 32 * i, headers[i]), main.u32(images + 32 * i + 24, static_cast<uint32_t>(strings)),
          main.u32(images + 32 * i + 28, 1);
      main.u64(imageText + 32 * i + 16, headers[i]), main.u32(imageText + 32 * i + 24, 0x1000);
      main.u32(imageText + 32 * i + 28, static_cast<uint32_t>(strings));
      main.text(strings, paths[i]);
      strings += strlen(paths[i]) + 1;
    }
    main.raw(subcaches, &sub.b[88], 16), main.u64(subcaches + 16, 0x10000), main.text(subcaches + 24, ".01");
    auto names = trie({{"main.dylib", pathTerminal(0)}, {"dep.dylib", pathTerminal(1)}, {"alias.dylib", pathTerminal(1)}},
                      "/usr/lib/lib");
    main.raw(0x6000, names.data(), names.size());
    main.u64(264, link), main.u64(272, names.size());
    auto exports = trie({{"_main_symbol", exportTerminal(0, 0x1800)},
                         {"_weak", exportTerminal(4, 0x1810)},
                         {"_again", [] { std::vector<uint8_t> t{8, 1}; t.insert(t.end(), {'_', 'p', 'u', 't', 's', 0}); return t; }()}});
    main.raw(0x6200, exports.data(), exports.size());
    CommandWriter c{main, 0x1000 + 32};
    c.segment("__TEXT", text + 0x1000, 0x3000, 0x1000, 0x3000, 5, 5, {{"__text", text + 0x1800, 0x100, 0x1800, 0x80000400}});
    c.segment("__DATA", data, 0x2000, 0x4000, 0x2000, 3, 3, {{"__data", data, 0x100, 0x4000, 0}});
    c.segment("__LINKEDIT", link, 0x1000, 0x6000, 0x1000, 1, 1);
    c.dylib(0xd, "/usr/lib/libmain.dylib");
    c.dylib(0xc, "/usr/lib/libdep.dylib");
    c.linkedit(0x80000033, 0x6200, static_cast<uint32_t>(exports.size()));
    c.finish(0x1000, 6);
    // Slide info v2 for DATA at file 0x6400: delta mask 0x00ffff0000000000, value_add BASE.
    size_t s = 0x6400;
    main.u32(s, 2), main.u32(s + 4, 4096), main.u32(s + 8, 40), main.u32(s + 12, 2), main.u32(s + 16, 0), main.u32(s + 20, 0);
    main.u64(s + 24, 0x00ffff0000000000ull), main.u64(s + 32, BASE);
    main.u16(s + 40, 0x10 / 4), main.u16(s + 42, 0x4000);
    // 0x4010 -> BASE+0x1800, next 0x20 bytes on; 0x4030 -> null, end.
    main.u64(0x4010, 0x1800 | (uint64_t(0x20 / 4) << 40));
    main.u64(0x4030, 0);
    sign(main, "com.example.fixture", 0x4000);
  }
  save(directory + "/dyld_shared_cache_x86_64", main);
  save(directory + "/dyld_shared_cache_x86_64.01", sub);
  if (mainOut)
    *mainOut = main;
}

// A provider library on disk with classic dyld info: two rebases, two binds, an export, and one interpose tuple.
inline Bytes provider() {
  Bytes f(0x3000);
  std::vector<uint8_t> rebase{0x11, 0x21, 0x00, 0x51, 0x30, 0x18, 0x51, 0x00};
  std::vector<uint8_t> bind{0x11, 0x40, '_', 'p', 'u', 't', 's', 0, 0x51, 0x71, 0x08, 0x90,
                            0x40, '_', 'o', 'p', 'e', 'n', 0, 0x71, 0x28, 0x90, 0x00};
  auto exports = trie({{"_fix", exportTerminal(0, 0x800)}});
  f.raw(0x2000, rebase.data(), rebase.size());
  f.raw(0x2040, bind.data(), bind.size());
  f.raw(0x2080, exports.data(), exports.size());
  f.u64(0x1000, 0x800), f.u64(0x1020, 0x808);
  CommandWriter c{f, 32};
  c.segment("__TEXT", 0, 0x1000, 0, 0x1000, 5, 5, {{"__text", 0x800, 0x10, 0x800, 0x80000400}});
  c.segment("__DATA", 0x1000, 0x1000, 0x1000, 0x1000, 3, 3,
            {{"__data", 0x1000, 0x20, 0x1000, 0}, {"__interpose", 0x1020, 0x10, 0x1020, 0x0d}});
  c.segment("__LINKEDIT", 0x2000, 0x1000, 0x2000, 0x1000, 1, 1);
  c.dylib(0xd, "/usr/lib/libfixture.dylib");
  c.dylib(0xc, "/usr/lib/libdep.dylib");
  size_t at = c.at;
  f.u32(at, 0x80000022), f.u32(at + 4, 48);
  f.u32(at + 8, 0x2000), f.u32(at + 12, static_cast<uint32_t>(rebase.size()));
  f.u32(at + 16, 0x2040), f.u32(at + 20, static_cast<uint32_t>(bind.size()));
  f.u32(at + 40, 0x2080), f.u32(at + 44, static_cast<uint32_t>(exports.size()));
  c.at += 48, c.count++;
  at = c.at;
  f.u32(at, 0x1b), f.u32(at + 4, 24);
  for (int i = 0; i < 16; i++)
    f.b[at + 8 + i] = static_cast<uint8_t>(0xa0 + i);
  c.at += 24, c.count++;
  c.finish(0, 6);
  return f;
}

} // namespace fixture
