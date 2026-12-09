// Writing one file of a family, once: its bytes are put together from the source mapping and what the phases
// add, hashed page by page for the code signature, then streamed to disk with an optional whole-file SHA-256.
// Nothing is kept in memory but the windows being worked on.
#pragma once
#include "edits.h"
#include "sign.h"
#include <functional>
#include <string>
#include <vector>

namespace cache {

// The bytes of one output file up to its code limit, described and not held. Three layers, each with one owner
// per byte: source pieces (ranges not given are zero), overlays (new bytes over a range) and edits (checked
// against what lies beneath them: source and overlay).
class Content {
public:
  struct Piece {
    uint64_t offset;
    Span bytes; // the caller keeps them alive (a file mapping, or a buffer of its own)
  };

  explicit Content(uint64_t limit) : limit(limit) {}
  uint64_t size() const { return limit; }
  // Refuses "content-outside-limit". Overlap is found by seal.
  void source(uint64_t offset, Span bytes);
  void overlay(uint64_t offset, Span bytes);
  // The edits of FILE in SET, which must stay alive and sealed.
  void edits(const EditSet &set, uint32_t file);
  // Sorts the layers; refuses "content-pieces-overlap" or "content-overlays-overlap".
  void seal();
  // After seal: the final bytes of OFFSET..+SIZE. Safe from several threads.
  void read(uint64_t offset, uint8_t *out, uint64_t size) const;

private:
  uint64_t limit;
  std::vector<Piece> pieces, overlays;
  const EditSet *set = nullptr;
  uint32_t file = 0;
  bool sealed = false;
  static void lay(const std::vector<Piece> &layer, bool zeroGaps, uint64_t offset, uint8_t *out, uint64_t size);
};

struct Written {
  uint64_t size;
  std::string sha256; // empty when the caller hashes on independent readback
  std::array<uint8_t, 16> uuid; // zero for a file written without a signature
  std::string cdhash;
  uint64_t reusedPages = 0;
};

struct WriteOptions {
  unsigned threads = 1;                     // for the page hashes; the bytes do not depend on it
  std::function<void(uint64_t)> wrote;      // called with the count of bytes just written
  std::function<bool()> stopping;           // true: stop, remove the file, refuse "stopped"
  bool hashOnWrite = true;
  const MappedFile *original = nullptr; // optional original member verified during this run
};

// Writes PATH (which must not exist) from CONTENT with dyld's cache signature. The content's header must already
// say where the signature goes (code limit and size at 40 and 48, as signatureGeometry gives them) and its UUID
// (88..104) must be zero: the UUID is derived from the content and set here. TEXTSIZE is the first mapping's size.
// On any failure the file is removed. Refuses "cannot-write" (detail: path) when the disk does.
Written writeSigned(const std::string &path, const Content &content, std::string_view identifier, uint64_t textSize,
                    const WriteOptions &options = {});
// The same without header rules or signature: for the sidecars.
Written writePlain(const std::string &path, const Content &content, const WriteOptions &options = {});

} // namespace cache
