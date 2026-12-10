// Bounded views of x86_64 Mach-O images: a library on disk and an image inside a cache are read into the same
// model (name, dependencies, exports), so a provider from the System stands beside the cache's own images.
#pragma once
#include "family.h"
#include <map>
#include <optional>
#include <string>
#include <vector>

namespace cache {

// Load command numbers the phases name.
enum : uint32_t {
  LC_SEGMENT_64 = 0x19, LC_SYMTAB = 0x2, LC_DYSYMTAB = 0xb, LC_LOAD_DYLIB = 0xc, LC_ID_DYLIB = 0xd,
  LC_LOAD_WEAK_DYLIB = 0x80000018, LC_REEXPORT_DYLIB = 0x8000001f, LC_LOAD_UPWARD_DYLIB = 0x80000023,
  LC_LAZY_LOAD_DYLIB = 0x20, LC_DYLD_INFO = 0x22, LC_DYLD_INFO_ONLY = 0x80000022, LC_DYLD_EXPORTS_TRIE = 0x80000033,
  LC_DYLD_CHAINED_FIXUPS = 0x80000034, LC_UUID = 0x1b, LC_CODE_SIGNATURE = 0x1d, LC_SEGMENT_SPLIT_INFO = 0x1e,
  LC_FUNCTION_STARTS = 0x26, LC_DATA_IN_CODE = 0x29, LC_SUB_FRAMEWORK = 0x12,
  DYLIB_USE_MARKER = 0x1a741800,
};

inline bool isDylibCommand(uint32_t cmd) {
  return cmd == LC_LOAD_DYLIB || cmd == LC_ID_DYLIB || cmd == LC_LOAD_WEAK_DYLIB || cmd == LC_REEXPORT_DYLIB ||
         cmd == LC_LOAD_UPWARD_DYLIB || cmd == LC_LAZY_LOAD_DYLIB;
}

// ---- Universal files ---------------------------------------------------------------------------------------

struct Slice {
  uint64_t offset, size;
  std::vector<std::pair<uint64_t, uint64_t>> all; // every slice (offset, size) of a universal file; empty: thin
};
// The one plain x86_64 (subtype 3) slice of DATA: the whole of a thin 64-bit file, or the slice of a universal one
// whose table is checked (count 1..64, alignment, no overlap, inside the file).
Slice x86Slice(Span data);

// ---- Load commands -----------------------------------------------------------------------------------------

struct LoadCommand {
  uint64_t where; // a cached image: the command's address; a file: its offset in the slice
  uint32_t cmd;
  Span raw;       // the whole command, at least 8 bytes, a multiple of 8
};
// The commands of the cache image at ADDRESS: an x86_64 dylib, dylinker or bundle whose commands fill sizeofcmds.
std::vector<LoadCommand> cachedCommands(const Family &family, uint64_t address);
// The commands of a thin slice. Refuses a size below 8 or not a multiple of 8, and a count that does not fill
// sizeofcmds. No rule about the file type: callers have their own.
std::vector<LoadCommand> sliceCommands(Span slice);

struct SectionRef {
  std::string segment, name;
  uint64_t address, size;
};
// (segment, name, address, size) of every section, in command order.
std::vector<SectionRef> sectionsOf(const std::vector<LoadCommand> &commands);

// ---- Exports -----------------------------------------------------------------------------------------------

struct Export {
  uint64_t flags = 0, value = 0, ordinal = 0, extra = 0;
  std::string importedName;
};
using Exports = std::map<std::string, Export, std::less<>>;

enum class TrieRules {
  Disk,   // names of at most 4096 characters; a reexport has no other flag
  Cached, // names of at most 65535 characters; a reexport may be weak
};
// Every export of a trie. Refuses cycles, depth over 512, more than a million nodes, unknown flags, a terminal
// with bytes left over, duplicate names, an edge that an earlier sibling shadows, and children outside the trie.
Exports readExportTrie(Span data, TrieRules rules);
// The flags of SYMBOL, or nothing: one walk down the trie without decoding it.
std::optional<uint64_t> trieFlags(Span data, std::string_view symbol);

// ---- Images ------------------------------------------------------------------------------------------------

struct Dependency {
  std::string path;
  uint32_t command;
  std::optional<uint32_t> useFlags; // of a dylib-use command in a cache image
  bool reexport() const { return useFlags ? (*useFlags & 2) != 0 : command == LC_REEXPORT_DYLIB; }
  bool upward() const { return useFlags ? (*useFlags & 4) != 0 : command == LC_LOAD_UPWARD_DYLIB; }
  bool weak() const { return useFlags ? (*useFlags & 1) != 0 : command == LC_LOAD_WEAK_DYLIB; }
};

struct Image {
  std::string installName;
  std::vector<Dependency> dependencies; // in load-command order: ordinal N is dependencies[N-1]
  Exports exports;
};

// A library on disk (thin, or universal with exactly one x86_64 slice): MH_DYLIB, or MH_BUNDLE when BUNDLEPATH
// gives its identity. Refuses dylib-use commands, legacy and lazy binding commands, a missing or second export
// trie, an export outside every segment, a reexport ordinal without a dependency.
Image readDiskImage(Span data, const std::optional<std::string> &bundlePath = {});
// The image at ADDRESS of a cache: one install name, one __LINKEDIT, one export trie inside it.
Image readCachedImage(const Family &family, uint64_t address);
// (address, size) of that image's export trie.
std::pair<uint64_t, uint64_t> cachedTrieRange(const Family &family, uint64_t address);

// ---- Imports -----------------------------------------------------------------------------------------------

struct Import {
  std::string symbol;
  int64_t ordinal;      // 1..: dependency; 0 self, -1 main executable, -2 flat, -3 weak lookup
  std::string provider; // the dependency's path, the image's own name, or "SPECIAL:..."
  bool weak, lazy;
  int64_t addend;
  uint32_t bindType;
  std::string source; // "bind", "lazy", "weak" or "chained"
  std::optional<uint64_t> address;    // classic: the bound field
  std::optional<uint32_t> tableIndex; // chained: the row of the imports table
};

struct ImportInfo {
  std::string format; // "chained" or "classic"
  std::vector<std::string> nonweakDefinitions;
  uint64_t importRecords, sliceOffset, sliceSize;
};

struct SegmentRange {
  uint64_t address, size, fileOffset, fileSize;
};

struct ImportTable {
  Image image;
  std::vector<Import> rows; // classic: every bind of the bind, weak and lazy streams; chained: the whole table
  ImportInfo info;
};
// Every import of a library on disk. Exactly one of classic dyld info and chained fixups must be there.
ImportTable readImports(Span file, const std::optional<std::string> &canonicalInstallName = {},
                        const std::optional<std::string> &bundlePath = {});
// The pieces, for readers that walk the commands themselves.
std::string importProvider(const Image &image, int64_t ordinal);
std::vector<Import> chainedImports(Span payload, const Image &image);
enum class BindStream { Bind, Lazy, Weak };
std::vector<Import> classicImports(Span stream, const Image &image, const std::vector<SegmentRange> &segments,
                                   BindStream kind, std::vector<std::string> *definitions = nullptr);

} // namespace cache
