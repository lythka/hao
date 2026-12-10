#include "patch_tables.h"
#include "../core/operation.h"
#include "../core/provider.h"
#include "../core/slide.h"
#include "../loaders/loaders.h"
#include "../prepare/graph.h"
#include "../worker.h"
#include "hao_worker.h"
#include <algorithm>
#include <array>
#include <cstring>
#include <filesystem>
#include <map>
#include <optional>
#include <set>
#include <unordered_map>
#include <unordered_set>

namespace patch {

namespace fs = std::filesystem;
using cache::add;
using cache::Family;
using cache::Span;

namespace {

constexpr uint64_t kMissingMarker = 0xBAD4007ull;

void require(bool ok, const char *reason, const std::string &detail = {}) {
  if (!ok)
    cache::refuse(reason, detail);
}

uint64_t parseHexU64(const std::string &s) {
  size_t pos = 0;
  unsigned long long v = std::stoull(s, &pos, 0);
  require(pos == s.size(), "bad-hex-u64", s);
  return uint64_t(v);
}

// Header index order (PatchTableV4.NAMES):
enum Arr : size_t {
  kImages = 0,
  kExports = 1,
  kClients = 2,
  kClientExports = 3,
  kLocations = 4,
  kNames = 5,
  kGotClients = 6,
  kGotExports = 7,
  kGotLocations = 8,
  kArrCount = 9
};

constexpr uint32_t kWidth[kArrCount] = {16, 8, 12, 12, 8, 1, 8, 12, 16};
// Payload concatenation order (lookup_tables.PATCH_ORDER): names goes LAST.
constexpr Arr kPayloadOrder[kArrCount] = {kImages, kExports, kClients,    kClientExports, kLocations,
                                          kGotClients, kGotExports, kGotLocations, kNames};

struct PatchArrays {
  std::array<std::string, kArrCount> data;
  bool operator==(const PatchArrays &o) const { return data == o.data; }
};

struct SliceRef {
  const uint8_t *ptr = nullptr;
  size_t len = 0;
};

struct ExportDesc {
  uint32_t targetIndex = 0;
  uint64_t implementation = 0;
  std::string symbol;
  uint32_t exportKind = 0;
  bool operator==(const ExportDesc &o) const {
    return targetIndex == o.targetIndex && implementation == o.implementation && symbol == o.symbol &&
           exportKind == o.exportKind;
  }
};

struct UseRow {
  std::string target, symbol, client;
  uint64_t implementation = 0, location = 0;
  uint32_t exportIndex = 0, exportKind = 0, addend = 0, high8 = 0;
  bool weakImport = false, isGot = false;
  std::optional<uint32_t> clientIndex;
};

struct NewUse {
  ExportDesc exp;
  uint32_t clientIndex = 0;
  uint64_t location = 0;
  uint32_t addend = 0, high8 = 0;
  bool weakImport = false;
};

template <class T> void appendPOD(std::string &out, const T &v) {
  out.append(reinterpret_cast<const char *>(&v), sizeof(T));
}

uint32_t u32At(const std::string &s, size_t off) {
  uint32_t v;
  std::memcpy(&v, s.data() + off, 4);
  return v;
}

uint64_t u64At(const std::string &s, size_t off) {
  uint64_t v;
  std::memcpy(&v, s.data() + off, 8);
  return v;
}

PatchArrays splitPatchArrays(Span data, uint64_t base, uint32_t imageCount) {
  require((base % 8) == 0 && data.size >= 152, "patch-table-header");
  require(data.u32(0) == 4 && data.u32(4) == 0, "patch-table-version");
  struct Info {
    uint64_t offset, count;
  };
  Info infos[kArrCount];
  std::vector<std::pair<uint64_t, uint64_t>> ranges;
  for (size_t i = 0; i < kArrCount; ++i) {
    uint64_t start = data.u64(8 + 16 * i), count = data.u64(16 + 16 * i);
    require(start >= base, "patch-array-below-base");
    uint64_t off = start - base;
    require(off >= 152 && off <= data.size && count <= (data.size - off) / kWidth[i], "patch-array-bounds");
    infos[i] = {off, count};
    if (count)
      ranges.push_back({off, off + count * kWidth[i]});
  }
  std::sort(ranges.begin(), ranges.end());
  for (size_t i = 0; i + 1 < ranges.size(); ++i)
    require(ranges[i].second <= ranges[i + 1].first, "patch-arrays-overlap");
  require(infos[kImages].count == imageCount && infos[kGotClients].count == imageCount, "patch-image-count");
  PatchArrays out;
  uint64_t cursor = 152;
  for (Arr a : kPayloadOrder) {
    require(infos[a].offset == cursor, "patch-noncanonical-packing");
    uint64_t n = infos[a].count * kWidth[a];
    out.data[a].assign(reinterpret_cast<const char *>(data.data + cursor), n);
    cursor += n;
  }
  require(cursor == data.size, "patch-trailing-bytes");
  return out;
}

void validatePatchArrays(const PatchArrays &arrays, uint32_t imageCount) {
  require(imageCount > 0, "patch-image-count");
  uint64_t counts[kArrCount];
  for (size_t i = 0; i < kArrCount; ++i) {
    require((arrays.data[i].size() % kWidth[i]) == 0, "patch-array-width");
    counts[i] = arrays.data[i].size() / kWidth[i];
  }
  require(counts[kImages] == imageCount && counts[kGotClients] == imageCount, "patch-image-counts-differ");

  const std::string &names = arrays.data[kNames];
  const std::string &exports = arrays.data[kExports];
  for (uint64_t i = 0; i < counts[kExports]; ++i) {
    uint32_t flags = u32At(exports, i * 8 + 4);
    uint32_t kind = flags >> 28, nameOff = flags & 0xfffffffu;
    require(kind == 0 || kind == 1 || kind == 8, "unknown-patch-export-kind");
    require(nameOff < names.size(), "patch-name-oob");
    size_t nul = names.find('\0', nameOff);
    require(nul != std::string::npos && nul > nameOff, "invalid-patch-export-name");
  }

  uint64_t cursors[kArrCount] = {};
  auto take = [&](Arr a, uint32_t start, uint32_t count) {
    require(start == cursors[a] && count <= counts[a] - start, "patch-partition-error");
    cursors[a] += count;
  };

  const std::string &images = arrays.data[kImages], &clients = arrays.data[kClients],
                    &clientExp = arrays.data[kClientExports], &gotClients = arrays.data[kGotClients],
                    &gotExp = arrays.data[kGotExports];
  for (uint32_t img = 0; img < imageCount; ++img) {
    uint32_t cStart = u32At(images, img * 16), cCount = u32At(images, img * 16 + 4),
             eStart = u32At(images, img * 16 + 8), eCount = u32At(images, img * 16 + 12);
    take(kClients, cStart, cCount);
    take(kExports, eStart, eCount);
    std::unordered_set<uint32_t> seenClients;
    for (uint32_t ci = cStart; ci < cStart + cCount; ++ci) {
      uint32_t client = u32At(clients, ci * 12), ceStart = u32At(clients, ci * 12 + 4),
               ceCount = u32At(clients, ci * 12 + 8);
      require(client < imageCount && seenClients.insert(client).second, "invalid-patch-client");
      take(kClientExports, ceStart, ceCount);
      std::unordered_set<uint32_t> seenImpls;
      for (uint32_t cei = ceStart; cei < ceStart + ceCount; ++cei) {
        uint32_t exp = u32At(clientExp, cei * 12), lStart = u32At(clientExp, cei * 12 + 4),
                 lCount = u32At(clientExp, cei * 12 + 8);
        require(exp >= eStart && exp < eStart + eCount, "patch-export-owner");
        require(seenImpls.insert(u32At(exports, exp * 8)).second, "ambiguous-client-impl");
        take(kLocations, lStart, lCount);
      }
    }
    uint32_t gStart = u32At(gotClients, img * 8), gCount = u32At(gotClients, img * 8 + 4);
    take(kGotExports, gStart, gCount);
    int64_t prevImpl = -1;
    for (uint32_t gi = gStart; gi < gStart + gCount; ++gi) {
      uint32_t exp = u32At(gotExp, gi * 12), lStart = u32At(gotExp, gi * 12 + 4),
               lCount = u32At(gotExp, gi * 12 + 8);
      require(exp >= eStart && exp < eStart + eCount, "got-export-owner");
      uint32_t impl = u32At(exports, exp * 8);
      require(int64_t(impl) > prevImpl, "got-exports-not-strictly-ordered");
      prevImpl = impl;
      take(kGotLocations, lStart, lCount);
    }
  }
  for (Arr a : {kClients, kExports, kClientExports, kLocations, kGotExports, kGotLocations})
    require(cursors[a] == counts[a], "orphan-patch-records");

  const std::string &locs = arrays.data[kLocations], &gotLocs = arrays.data[kGotLocations];
  for (uint64_t i = 0; i < counts[kLocations]; ++i)
    require((u32At(locs, i * 8 + 4) & 1u) == 0, "auth-patch-unsupported");
  for (uint64_t i = 0; i < counts[kGotLocations]; ++i) {
    require((u32At(gotLocs, i * 16 + 8) & 1u) == 0, "auth-got-unsupported");
    require(u32At(gotLocs, i * 16 + 12) == 0, "nonzero-got-padding");
  }
}

std::string serializePatchArrays(const PatchArrays &arrays, uint64_t base, uint32_t imageCount, uint64_t reserve = 0) {
  require((base % 8) == 0, "patch-base-align");
  validatePatchArrays(arrays, imageCount);
  uint64_t total = 152;
  for (Arr a : kPayloadOrder)
    total = add(total, arrays.data[a].size());
  require(reserve == 0 || total <= reserve, "patch-table-exceeds-reserve");

  uint64_t addrs[kArrCount], counts[kArrCount];
  uint64_t cursor = 152;
  for (Arr a : kPayloadOrder) {
    addrs[a] = add(base, cursor);
    counts[a] = arrays.data[a].size() / kWidth[a];
    cursor += arrays.data[a].size();
  }
  std::string out;
  out.reserve(total);
  uint32_t ver = 4, locVer = 0;
  appendPOD(out, ver);
  appendPOD(out, locVer);
  for (size_t i = 0; i < kArrCount; ++i) {
    appendPOD(out, addrs[i]);
    appendPOD(out, counts[i]);
  }
  for (Arr a : kPayloadOrder)
    out.append(arrays.data[a]);
  require(splitPatchArrays(Span(out), base, imageCount) == arrays, "patch-roundtrip-differs");
  return out;
}

std::vector<UseRow> imageUses(const PatchArrays &arrays, const std::vector<cache::ImageEntry> &images,
                              uint64_t cacheBase, uint32_t imgIdx) {
  uint32_t cStart = u32At(arrays.data[kImages], imgIdx * 16), cCount = u32At(arrays.data[kImages], imgIdx * 16 + 4),
           eStart = u32At(arrays.data[kImages], imgIdx * 16 + 8), eCount = u32At(arrays.data[kImages], imgIdx * 16 + 12);
  auto readExport = [&](uint32_t expIdx) {
    require(expIdx >= eStart && expIdx < eStart + eCount, "export-owner-mismatch");
    uint32_t implOff = u32At(arrays.data[kExports], expIdx * 8);
    uint32_t flags = u32At(arrays.data[kExports], expIdx * 8 + 4);
    uint32_t kind = flags >> 28, nameOff = flags & 0xfffffffu;
    require(kind == 0 || kind == 1 || kind == 8, "unknown-patch-kind");
    size_t nul = arrays.data[kNames].find('\0', nameOff);
    require(nul != std::string::npos && nul > nameOff, "patch-name-oob");
    UseRow r;
    r.target = images[imgIdx].path;
    r.symbol = arrays.data[kNames].substr(nameOff, nul - nameOff);
    r.implementation = add(images[imgIdx].address, implOff);
    r.exportIndex = expIdx;
    r.exportKind = kind;
    return r;
  };
  auto decodeMeta = [](UseRow &r, uint32_t word) {
    require((word & 1u) == 0, "auth-patch-unsupported");
    r.weakImport = (word & 0x100u) != 0;
    r.addend = word >> 9;
    r.high8 = ((word >> 1) & 0x7fu) << 1;
  };

  std::vector<UseRow> rows;
  std::set<std::pair<bool, uint64_t>> seen;
  for (uint32_t ci = cStart; ci < cStart + cCount; ++ci) {
    uint32_t client = u32At(arrays.data[kClients], ci * 12), ceStart = u32At(arrays.data[kClients], ci * 12 + 4),
             ceCount = u32At(arrays.data[kClients], ci * 12 + 8);
    require(client < images.size(), "patch-client-oob");
    for (uint32_t cei = ceStart; cei < ceStart + ceCount; ++cei) {
      uint32_t exp = u32At(arrays.data[kClientExports], cei * 12),
               lStart = u32At(arrays.data[kClientExports], cei * 12 + 4),
               lCount = u32At(arrays.data[kClientExports], cei * 12 + 8);
      UseRow baseRow = readExport(exp);
      for (uint32_t li = lStart; li < lStart + lCount; ++li) {
        uint32_t off = u32At(arrays.data[kLocations], li * 8), word = u32At(arrays.data[kLocations], li * 8 + 4);
        UseRow r = baseRow;
        decodeMeta(r, word);
        r.isGot = false;
        r.location = add(images[client].address, off);
        r.clientIndex = client;
        r.client = images[client].path;
        require(seen.insert({false, r.location}).second, "dup-patch-location");
        rows.push_back(std::move(r));
      }
    }
  }
  uint32_t gStart = u32At(arrays.data[kGotClients], imgIdx * 8), gCount = u32At(arrays.data[kGotClients], imgIdx * 8 + 4);
  for (uint32_t gi = gStart; gi < gStart + gCount; ++gi) {
    uint32_t exp = u32At(arrays.data[kGotExports], gi * 12), lStart = u32At(arrays.data[kGotExports], gi * 12 + 4),
             lCount = u32At(arrays.data[kGotExports], gi * 12 + 8);
    UseRow baseRow = readExport(exp);
    for (uint32_t li = lStart; li < lStart + lCount; ++li) {
      uint64_t off = u64At(arrays.data[kGotLocations], li * 16);
      uint32_t word = u32At(arrays.data[kGotLocations], li * 16 + 8), pad = u32At(arrays.data[kGotLocations], li * 16 + 12);
      require(pad == 0, "nonzero-got-padding");
      UseRow r = baseRow;
      decodeMeta(r, word);
      r.isGot = true;
      r.location = add(cacheBase, off);
      require(seen.insert({true, r.location}).second, "dup-got-location");
      rows.push_back(std::move(r));
    }
  }
  return rows;
}

uint32_t metadataWord(uint32_t addend, bool weakImport, uint32_t high8) {
  require(addend < (1u << 23) && high8 <= 254 && (high8 % 2) == 0, "patch-meta-range");
  return (addend << 9) | (weakImport ? 0x100u : 0u) | high8;
}

struct TransformStats {
  size_t retiredClientLocations = 0, migratedLocations = 0, missingLocations = 0, newLocations = 0;
};

PatchArrays transformPatchArrays(const PatchArrays &arrays, const std::vector<cache::ImageEntry> &oldImages,
                                 const std::vector<cache::ImageEntry> &finalImages, const std::set<uint32_t> &replaced,
                                 const std::map<uint32_t, std::optional<ExportDesc>> &remaps,
                                 const std::vector<NewUse> &newUses, TransformStats &stats) {
  validatePatchArrays(arrays, uint32_t(oldImages.size()));
  require(finalImages.size() >= oldImages.size(), "final-graph-shrank");
  for (size_t i = 0; i < oldImages.size(); ++i)
    require(oldImages[i].path == finalImages[i].path, "final-graph-reordered");
  std::set<uint32_t> changedHeaders;
  for (size_t i = 0; i < oldImages.size(); ++i)
    if (oldImages[i].address != finalImages[i].address)
      changedHeaders.insert(uint32_t(i));
  require(changedHeaders == replaced, "replaced-set-differs-from-headers");

  PatchArrays out;
  out.data[kNames] = arrays.data[kNames];
  std::unordered_map<std::string, uint32_t> newNameOffsets;
  auto exportTuple = [&](const ExportDesc &d) -> std::tuple<uint32_t, uint32_t, uint32_t> {
    require(d.targetIndex < finalImages.size(), "patch-target-oob");
    uint64_t off = d.implementation - finalImages[d.targetIndex].address;
    require(d.implementation >= finalImages[d.targetIndex].address && off <= UINT32_MAX, "export-impl-range");
    require(!d.symbol.empty() && d.symbol.find('\0') == std::string::npos, "invalid-export-symbol");
    for (unsigned char c : d.symbol)
      require(c < 128, "non-ascii-export-symbol");
    require(d.exportKind == 0 || d.exportKind == 1 || d.exportKind == 8, "unknown-export-kind");
    auto it = newNameOffsets.find(d.symbol);
    uint32_t nameOff;
    if (it == newNameOffsets.end()) {
      nameOff = uint32_t(out.data[kNames].size());
      newNameOffsets[d.symbol] = nameOff;
      out.data[kNames].append(d.symbol);
      out.data[kNames].push_back('\0');
    } else {
      nameOff = it->second;
    }
    require(nameOff < (1u << 28), "patch-name-offset-overflow");
    return {d.targetIndex, uint32_t(off), (d.exportKind << 28) | nameOff};
  };

  struct Incoming {
    int64_t client; // -1 for GOT
    uint32_t impl, flags;
    std::string ownedPayload; // non-empty for newUses
    SliceRef ref;             // points into arrays if ownedPayload is empty
  };
  std::unordered_map<uint32_t, std::vector<Incoming>> incoming;
  std::set<uint32_t> usedRemaps;

  auto migrate = [&](uint32_t expIdx, int64_t client, SliceRef ref, uint32_t count) {
    auto it = remaps.find(expIdx);
    require(it != remaps.end(), "missing-export-resolution");
    usedRemaps.insert(expIdx);
    if (!it->second) {
      stats.missingLocations += count;
      return;
    }
    auto [tgt, off, flags] = exportTuple(*it->second);
    incoming[tgt].push_back({client, off, flags, {}, ref});
    stats.migratedLocations += count;
  };

  for (uint32_t tgt : replaced) {
    uint32_t cStart = u32At(arrays.data[kImages], tgt * 16), cCount = u32At(arrays.data[kImages], tgt * 16 + 4);
    for (uint32_t ci = cStart; ci < cStart + cCount; ++ci) {
      uint32_t client = u32At(arrays.data[kClients], ci * 12), ceStart = u32At(arrays.data[kClients], ci * 12 + 4),
               ceCount = u32At(arrays.data[kClients], ci * 12 + 8);
      for (uint32_t cei = ceStart; cei < ceStart + ceCount; ++cei) {
        uint32_t exp = u32At(arrays.data[kClientExports], cei * 12),
                 lStart = u32At(arrays.data[kClientExports], cei * 12 + 4),
                 lCount = u32At(arrays.data[kClientExports], cei * 12 + 8);
        if (replaced.count(client))
          stats.retiredClientLocations += lCount;
        else
          migrate(exp, client,
                  {reinterpret_cast<const uint8_t *>(arrays.data[kLocations].data() + lStart * 8ull), lCount * 8ull},
                  lCount);
      }
    }
    uint32_t gStart = u32At(arrays.data[kGotClients], tgt * 8), gCount = u32At(arrays.data[kGotClients], tgt * 8 + 4);
    for (uint32_t gi = gStart; gi < gStart + gCount; ++gi) {
      uint32_t exp = u32At(arrays.data[kGotExports], gi * 12), lStart = u32At(arrays.data[kGotExports], gi * 12 + 4),
               lCount = u32At(arrays.data[kGotExports], gi * 12 + 8);
      migrate(exp, -1,
              {reinterpret_cast<const uint8_t *>(arrays.data[kGotLocations].data() + lStart * 16ull), lCount * 16ull},
              lCount);
    }
  }
  require(usedRemaps.size() == remaps.size(), "unused-export-resolution");

  std::unordered_set<uint64_t> seenNewLocs;
  for (const auto &u : newUses) {
    require(replaced.count(u.clientIndex) || (u.clientIndex >= oldImages.size() && u.clientIndex < finalImages.size()),
            "new-use-not-provider");
    require(seenNewLocs.insert(u.location).second, "dup-new-patch-loc");
    uint64_t off = u.location - finalImages[u.clientIndex].address;
    require(u.location >= finalImages[u.clientIndex].address && off <= UINT32_MAX, "client-loc-offset-range");
    uint32_t w = metadataWord(u.addend, u.weakImport, u.high8);
    auto [tgt, impl, flags] = exportTuple(u.exp);
    std::string payload(8, '\0');
    uint32_t o32 = uint32_t(off);
    std::memcpy(payload.data(), &o32, 4);
    std::memcpy(payload.data() + 4, &w, 4);
    incoming[tgt].push_back({u.clientIndex, impl, flags, std::move(payload), {}});
    ++stats.newLocations;
  }

  auto mergeLocs = [](const std::vector<SliceRef> &spans, size_t width, std::string &scratch) -> SliceRef {
    if (spans.size() == 1)
      return spans[0];
    scratch.clear();
    if (width == 8) {
      std::unordered_map<uint32_t, uint64_t> seen;
      for (auto sp : spans)
        for (size_t at = 0; at < sp.len; at += 8) {
          uint32_t a;
          uint64_t rec;
          std::memcpy(&a, sp.ptr + at, 4);
          std::memcpy(&rec, sp.ptr + at, 8);
          auto [it, ins] = seen.emplace(a, rec);
          if (!ins)
            require(it->second == rec, "conflicting-patch-loc");
          else
            appendPOD(scratch, rec);
        }
    } else {
      std::map<uint64_t, std::array<uint8_t, 16>> seen;
      for (auto sp : spans)
        for (size_t at = 0; at < sp.len; at += 16) {
          uint64_t a;
          std::array<uint8_t, 16> rec;
          std::memcpy(&a, sp.ptr + at, 8);
          std::memcpy(rec.data(), sp.ptr + at, 16);
          auto [it, ins] = seen.emplace(a, rec);
          if (!ins)
            require(it->second == rec, "conflicting-got-loc");
        }
      for (const auto &[_, rec] : seen)
        scratch.append(reinterpret_cast<const char *>(rec.data()), 16);
    }
    return {reinterpret_cast<const uint8_t *>(scratch.data()), scratch.size()};
  };

  std::string mergeBuf;
  for (uint32_t tgt = 0; tgt < finalImages.size(); ++tgt) {
    if ((tgt & 255u) == 0)
      worker::running();
    std::map<uint32_t, uint32_t> expMap;
    std::map<int64_t, std::map<uint32_t, std::vector<SliceRef>>> groups;
    auto addGroup = [&](int64_t client, uint32_t impl, uint32_t flags, SliceRef ref) {
      require(ref.len > 0, "empty-patch-block");
      auto [it, ins] = expMap.emplace(impl, flags);
      if (!ins)
        require((it->second >> 28) == (flags >> 28), "coalesced-export-kind-differs");
      groups[client][impl].push_back(ref);
    };

    if (tgt < oldImages.size() && !replaced.count(tgt)) {
      uint32_t cStart = u32At(arrays.data[kImages], tgt * 16), cCount = u32At(arrays.data[kImages], tgt * 16 + 4);
      for (uint32_t ci = cStart; ci < cStart + cCount; ++ci) {
        uint32_t client = u32At(arrays.data[kClients], ci * 12), ceStart = u32At(arrays.data[kClients], ci * 12 + 4),
                 ceCount = u32At(arrays.data[kClients], ci * 12 + 8);
        for (uint32_t cei = ceStart; cei < ceStart + ceCount; ++cei) {
          uint32_t exp = u32At(arrays.data[kClientExports], cei * 12),
                   lStart = u32At(arrays.data[kClientExports], cei * 12 + 4),
                   lCount = u32At(arrays.data[kClientExports], cei * 12 + 8);
          if (replaced.count(client)) {
            stats.retiredClientLocations += lCount;
            continue;
          }
          addGroup(client, u32At(arrays.data[kExports], exp * 8), u32At(arrays.data[kExports], exp * 8 + 4),
                   {reinterpret_cast<const uint8_t *>(arrays.data[kLocations].data() + lStart * 8ull), lCount * 8ull});
        }
      }
      uint32_t gStart = u32At(arrays.data[kGotClients], tgt * 8), gCount = u32At(arrays.data[kGotClients], tgt * 8 + 4);
      for (uint32_t gi = gStart; gi < gStart + gCount; ++gi) {
        uint32_t exp = u32At(arrays.data[kGotExports], gi * 12), lStart = u32At(arrays.data[kGotExports], gi * 12 + 4),
                 lCount = u32At(arrays.data[kGotExports], gi * 12 + 8);
        addGroup(-1, u32At(arrays.data[kExports], exp * 8), u32At(arrays.data[kExports], exp * 8 + 4),
                 {reinterpret_cast<const uint8_t *>(arrays.data[kGotLocations].data() + lStart * 16ull), lCount * 16ull});
      }
    }
    if (auto it = incoming.find(tgt); it != incoming.end()) {
      for (const auto &inc : it->second) {
        SliceRef ref = inc.ownedPayload.empty()
                           ? inc.ref
                           : SliceRef{reinterpret_cast<const uint8_t *>(inc.ownedPayload.data()), inc.ownedPayload.size()};
        addGroup(inc.client, inc.impl, inc.flags, ref);
      }
    }

    uint32_t expStart = uint32_t(out.data[kExports].size() / 8);
    std::unordered_map<uint32_t, uint32_t> expIndexes;
    for (const auto &[impl, flags] : expMap) {
      expIndexes[impl] = uint32_t(out.data[kExports].size() / 8);
      appendPOD(out.data[kExports], impl);
      appendPOD(out.data[kExports], flags);
    }
    uint32_t clientStart = uint32_t(out.data[kClients].size() / 12);
    for (const auto &[client, implMap] : groups) {
      if (client < 0)
        continue;
      uint32_t ceStart = uint32_t(out.data[kClientExports].size() / 12);
      for (const auto &[impl, spans] : implMap) {
        SliceRef pl = mergeLocs(spans, 8, mergeBuf);
        uint32_t eIdx = expIndexes.at(impl), lStart = uint32_t(out.data[kLocations].size() / 8),
                 lCount = uint32_t(pl.len / 8);
        appendPOD(out.data[kClientExports], eIdx);
        appendPOD(out.data[kClientExports], lStart);
        appendPOD(out.data[kClientExports], lCount);
        out.data[kLocations].append(reinterpret_cast<const char *>(pl.ptr), pl.len);
      }
      uint32_t c32 = uint32_t(client), ceCount = uint32_t(implMap.size());
      appendPOD(out.data[kClients], c32);
      appendPOD(out.data[kClients], ceStart);
      appendPOD(out.data[kClients], ceCount);
    }
    uint32_t clientCount = uint32_t(out.data[kClients].size() / 12) - clientStart;
    uint32_t expCount = uint32_t(expMap.size());
    appendPOD(out.data[kImages], clientStart);
    appendPOD(out.data[kImages], clientCount);
    appendPOD(out.data[kImages], expStart);
    appendPOD(out.data[kImages], expCount);

    uint32_t gotStart = uint32_t(out.data[kGotExports].size() / 12);
    if (auto it = groups.find(-1); it != groups.end()) {
      for (const auto &[impl, spans] : it->second) {
        SliceRef pl = mergeLocs(spans, 16, mergeBuf);
        uint32_t eIdx = expIndexes.at(impl), lStart = uint32_t(out.data[kGotLocations].size() / 16),
                 lCount = uint32_t(pl.len / 16);
        appendPOD(out.data[kGotExports], eIdx);
        appendPOD(out.data[kGotExports], lStart);
        appendPOD(out.data[kGotExports], lCount);
        out.data[kGotLocations].append(reinterpret_cast<const char *>(pl.ptr), pl.len);
      }
    }
    uint32_t gotCount = uint32_t(out.data[kGotExports].size() / 12) - gotStart;
    appendPOD(out.data[kGotClients], gotStart);
    appendPOD(out.data[kGotClients], gotCount);
  }
  size_t pad = (4 - (out.data[kNames].size() & 3)) & 3;
  out.data[kNames].append(pad, '\0');
  validatePatchArrays(out, uint32_t(finalImages.size()));
  return out;
}

struct SlideLookup {
  const Family &family;
  const std::vector<cache::FamilySlide> &slides;
  struct Entry {
    uint64_t lo, hi;
    size_t idx;
  };
  std::vector<Entry> entries;

  SlideLookup(const Family &f, const std::vector<cache::FamilySlide> &s) : family(f), slides(s) {
    for (size_t i = 0; i < slides.size(); ++i) {
      const auto &m = f.files[slides[i].file]->mappings[slides[i].mapping];
      entries.push_back({m.address, add(m.address, m.size), i});
    }
    std::sort(entries.begin(), entries.end(), [](const Entry &a, const Entry &b) { return a.lo < b.lo; });
  }

  std::pair<const cache::FamilySlide *, uint64_t> pointer(uint64_t addr) const {
    auto it = std::upper_bound(entries.begin(), entries.end(), addr,
                               [](uint64_t a, const Entry &e) { return a < e.lo; });
    require(it != entries.begin(), "pointer-no-slide-mapping");
    --it;
    require(addr + 8 <= it->hi, "pointer-no-slide-mapping");
    const auto &fs = slides[it->idx];
    return {&fs, fs.info.pointer(addr - it->lo).target};
  }
};

std::unordered_map<uint64_t, uint32_t> patchableObjects(const Family &candidate, const SlideLookup &sl,
                                                        size_t &classCount, size_t &cfobjCount) {
  std::unordered_set<uint64_t> classes, singletons;
  for (const auto &img : candidate.images) {
    worker::running();
    bool sawSingletons = false;
    for (const auto &cmd : cache::cachedCommands(candidate, img.address)) {
      if (cmd.cmd != cache::LC_SEGMENT_64)
        continue;
      uint32_t nsects = cmd.raw.u32(64);
      require(cmd.raw.size == 72 + 80ull * nsects, "segment-section-size");
      for (uint32_t i = 0; i < nsects; ++i) {
        Span sec = cmd.raw.sub(72 + 80ull * i, 80);
        size_t nlen = 0;
        while (nlen < 16 && sec.u8(nlen) != 0)
          ++nlen;
        std::string_view name(reinterpret_cast<const char *>(sec.data), nlen);
        uint64_t addr = sec.u64(32), sz = sec.u64(40);
        if (name == "__objc_classlist") {
          require((sz % 8) == 0, "misaligned-classlist");
          for (uint64_t off = 0; off < sz; off += 8) {
            uint64_t cls = sl.pointer(addr + off).second;
            require(cls != 0, "null-classlist-entry");
            uint64_t meta = sl.pointer(cls).second;
            require(meta != 0, "null-class-isa");
            classes.insert(cls);
            classes.insert(meta);
          }
        } else if (name == "__const_cfobj2" && !sawSingletons) {
          sawSingletons = true;
          uint32_t reserved2 = sec.u32(72);
          if ((sz % 16) == 0 && reserved2 == 16)
            for (uint64_t off = 0; off < sz; off += 16)
              singletons.insert(addr + off);
        }
      }
    }
  }
  classCount = classes.size();
  cfobjCount = singletons.size();
  std::unordered_map<uint64_t, uint32_t> kinds;
  kinds.reserve(singletons.size() + classes.size());
  for (uint64_t a : singletons)
    kinds[a] = 1;
  for (uint64_t a : classes)
    kinds[a] = 8;
  return kinds;
}

std::string missingUsePolicy(const UseRow &r) {
  if (r.addend != 0 || r.high8 != 0)
    return {};
  if (r.isGot)
    return r.weakImport ? "weak-null" : "marker";
  if (!r.weakImport &&
      (r.symbol.rfind("_OBJC_CLASS_$_", 0) == 0 || r.symbol.rfind("_OBJC_METACLASS_$_", 0) == 0))
    return "retained";
  return {};
}

} // namespace

PatchResult buildPatchTables(const Family &source, const Family &candidate, const json::Value &plan,
                             const assemble::MetadataLayout &layout,
                             const std::vector<std::pair<std::string, const cache::Image *>> &providers) {
  PatchResult res;

  // 1. Final path trie (preserving all original aliases + added provider image paths).
  auto oldAliases = cache::readPathTrie(source.pathTrie(), uint32_t(source.images.size()));
  require(candidate.images.size() >= source.images.size(), "final-images-shrank");
  std::map<std::string, uint64_t> finalAliases;
  for (const auto &[k, v] : oldAliases)
    finalAliases[k] = v;
  for (size_t i = 0; i < source.images.size(); ++i) {
    require(candidate.images[i].path == source.images[i].path, "orig-image-index-changed");
    auto it = oldAliases.find(source.images[i].path);
    require(it != oldAliases.end() && it->second == i, "orig-trie-image-disagree");
  }
  for (size_t i = source.images.size(); i < candidate.images.size(); ++i)
    require(finalAliases.emplace(candidate.images[i].path, uint64_t(i)).second, "added-path-alias-collision");
  res.pathTrie = loaders::writePathTrie(finalAliases, uint64_t(candidate.images.size()));
  require(res.pathTrie.size() <= layout.slots.at("path_trie").reserve, "path-trie-exceeds-reserve");

  // 2. Original PatchTableV4 split + serialization & semantic roundtrip control.
  uint64_t patchAddr = source.main().bytes().u64(152), patchSize = source.main().bytes().u64(160);
  Span rawPatch = source.read(patchAddr, patchSize);
  PatchArrays origArrays = splitPatchArrays(rawPatch, patchAddr, uint32_t(source.images.size()));
  std::string repeated = serializePatchArrays(origArrays, patchAddr, uint32_t(source.images.size()));
  require(Span(repeated).equals(rawPatch), "orig-patch-serialization-differs");
  TransformStats ctrlStats;
  PatchArrays ctrl = transformPatchArrays(origArrays, source.images, source.images, {}, {}, {}, ctrlStats);
  require(ctrl == origArrays, "orig-patch-semantic-control-differs");

  // 3. FinalGraph resolution + patchable objects + replaced target uses.
  prepare::Graph graph(source, providers);
  std::unordered_map<std::string, uint32_t> finalIdx;
  for (size_t i = 0; i < candidate.images.size(); ++i)
    finalIdx[candidate.images[i].path] = uint32_t(i);
  std::set<uint32_t> replaced;
  for (const auto &p : plan.at("providers").list())
    if (p.at("image_record").find("original_header"))
      replaced.insert(uint32_t(p.at("image_record").at("image_index").u64()));

  auto oldSlidesVec = cache::familySlides(source), finalSlidesVec = cache::familySlides(candidate);
  SlideLookup oldSlides(source, oldSlidesVec), finalSlides(candidate, finalSlidesVec);
  auto kinds = patchableObjects(candidate, finalSlides, res.classObjects, res.cfobj2Objects);

  auto resolveExport = [&](const std::string &path, const std::string &sym) -> std::pair<std::optional<ExportDesc>, json::Value> {
    json::Value found = graph.resolve(path, sym);
    if (found.at("status").str() == "missing_symbol")
      return {std::nullopt, std::move(found)};
    require(found.at("status").str() == "resolved" && found.at("kind").str() == "regular" &&
                !found.at("function_variant").boolean(),
            "unreviewed-export-semantics", sym);
    uint32_t idx = finalIdx.at(found.at("provider").str());
    uint64_t impl = add(candidate.images[idx].address, parseHexU64(found.at("input_offset").str()));
    candidate.read(impl, 1);
    auto ki = kinds.find(impl);
    ExportDesc desc{idx, impl, found.at("symbol").str(), ki == kinds.end() ? 0u : ki->second};
    return {std::move(desc), std::move(found)};
  };

  struct Hook {
    std::string interposer, origProvider, symbol;
    uint32_t origImgIdx;
    uint64_t original, replacement;
    bool origInProvider;
  };
  std::vector<Hook> hooks;
  std::map<std::pair<std::string, std::string>, size_t> hookByKey;
  if (auto *inter = plan.find("interpositions")) {
    for (const auto &h : inter->list()) {
      Hook hk{h.at("interposer").str(),          h.at("original_provider").str(),
              h.at("symbol").str(),              uint32_t(h.at("original_image_index").u64()),
              h.at("original").u64(),            h.at("replacement").u64(),
              h.at("original_in_provider").boolean()};
      hookByKey[{hk.origProvider, hk.symbol}] = hooks.size();
      hooks.push_back(std::move(hk));
    }
  }

  std::vector<UseRow> sourceRows;
  std::set<std::tuple<std::string, bool, uint64_t>> seenSrc;
  for (uint32_t tgt : replaced) {
    require(tgt < source.images.size(), "replaced-target-oob");
    for (auto &row : imageUses(origArrays, source.images, source.base, tgt)) {
      if (row.clientIndex && replaced.count(*row.clientIndex))
        continue;
      require(seenSrc.emplace(row.target, row.isGot, row.location).second, "dup-external-reference");
      sourceRows.push_back(std::move(row));
    }
  }

  std::map<uint32_t, std::optional<ExportDesc>> remaps;
  std::unordered_set<uint64_t> editedLocs;
  for (const auto &row : sourceRows) {
    auto [found, resolved] = resolveExport(row.target, row.symbol);
    auto [rit, ins] = remaps.emplace(row.exportIndex, found);
    if (!ins)
      require(rit->second == found, "inconsistent-export-resolution", row.symbol);
    uint64_t expected = (row.implementation + row.addend) | (uint64_t(row.high8) << 56);
    auto [oldFs, oldPtr] = oldSlides.pointer(row.location);
    auto [finFs, finPtr] = finalSlides.pointer(row.location);
    (void)oldFs;
    require(oldPtr == expected && finPtr == expected, "pointer-disagrees-with-patch-table");
    const auto &finMap = candidate.files[finFs->file]->mappings[finFs->mapping];
    if (!found) {
      std::string pol = missingUsePolicy(row);
      require(!pol.empty(), "missing-export-unreviewed", row.symbol);
      ++res.missingCount;
      if (pol == "retained")
        continue;
      if (pol == "weak-null") {
        finFs->info.retarget(row.location - finMap.address, expected, 0);
        res.pointerEdits.push_back({row.location, expected, 0, true, true});
      } else {
        res.pointerEdits.push_back({row.location, expected, kMissingMarker, true, false});
      }
      editedLocs.insert(row.location);
    } else {
      uint64_t val = (found->implementation + row.addend) | (uint64_t(row.high8) << 56);
      auto hi = hookByKey.find({resolved.at("provider").str(), resolved.at("symbol").str()});
      if (hi != hookByKey.end()) {
        const auto &hk = hooks[hi->second];
        require(found->implementation == hk.original, "interposed-provider-orig-differs");
        val = (hk.replacement + row.addend) | (uint64_t(row.high8) << 56);
      }
      finFs->info.retarget(row.location - finMap.address, expected, val);
      res.pointerEdits.push_back({row.location, expected, val, true, true});
      editedLocs.insert(row.location);
    }
  }

  // 4. Interpositions targeting non-replaced Apple cache images.
  for (const auto &hk : hooks) {
    if (hk.origInProvider) {
      require(replaced.count(hk.origImgIdx) || hk.origImgIdx >= source.images.size(), "provider-orig-unmigrated");
      continue;
    }
    require(!replaced.count(hk.origImgIdx), "interposed-orig-replaced");
    for (const auto &row : imageUses(origArrays, source.images, source.base, hk.origImgIdx)) {
      if (row.symbol != hk.symbol)
        continue;
      require(row.implementation == hk.original, "interposed-orig-addr-differs");
      if (row.clientIndex && replaced.count(*row.clientIndex))
        continue;
      require(editedLocs.insert(row.location).second, "interposed-use-already-edited");
      uint64_t expected = (row.implementation + row.addend) | (uint64_t(row.high8) << 56);
      auto [finFs, finPtr] = finalSlides.pointer(row.location);
      require(finPtr == expected, "interposed-use-not-original");
      uint64_t val = (hk.replacement + row.addend) | (uint64_t(row.high8) << 56);
      const auto &finMap = candidate.files[finFs->file]->mappings[finFs->mapping];
      finFs->info.retarget(row.location - finMap.address, expected, val);
      res.pointerEdits.push_back({row.location, expected, val, true, true});
    }
  }

  // 5. New provider bind uses from plan["providers"].
  std::vector<NewUse> newUses;
  for (const auto &p : plan.at("providers").list()) {
    const auto &packed = p.at("pointer_fixups");
    const auto &bindings = packed.at("bindings").list();
    uint32_t clientImg = uint32_t(p.at("image_record").at("image_index").u64());
    const std::string &provPath = p.at("path").str();
    for (const auto &row : packed.at("bind_rows").list()) {
      uint64_t loc = row.list().at(2).u64();
      size_t bIdx = size_t(row.list().at(4).u64());
      const auto &binding = bindings.at(bIdx);
      const auto &rec = binding.at("binding"), &resolved = binding.at("resolution");
      auto [found, _] = resolveExport(resolved.at("provider").str(), resolved.at("symbol").str());
      require(found.has_value(), "provider-bind-unresolved");
      uint32_t addend = uint32_t(rec.at("addend").u64());
      bool weak = rec.at("weak_import").boolean();
      uint64_t target = binding.at("target").u64();
      auto hi = hookByKey.find({resolved.at("provider").str(), resolved.at("symbol").str()});
      std::string inter = binding.find("interpose") && binding.at("interpose").isString() ? binding.at("interpose").str() : "";
      if (inter == "own-call-through") {
        require(hi != hookByKey.end() && hooks[hi->second].interposer == provPath &&
                    found->implementation + addend == target,
                "interposer-call-through-differs");
        ++res.ownCallsThrough;
        continue;
      }
      uint64_t expected = (inter == "retargeted") ? hooks[hi->second].replacement : (found->implementation + addend);
      require((hi != hookByKey.end()) == (inter == "retargeted") && expected == target, "provider-bind-disagrees");
      require(finalSlides.pointer(loc).second == target, "emitted-provider-ptr-disagrees");
      newUses.push_back({*found, clientImg, loc, addend, 0, weak});
    }
  }
  require(newUses.size() + res.ownCallsThrough == plan.at("resolved_pointer_bind_uses").u64(),
          "provider-bind-coverage-differs");

  // 6. Transform & serialize final PatchTableV4.
  TransformStats finalStats;
  PatchArrays finalArrays =
      transformPatchArrays(origArrays, source.images, candidate.images, replaced, remaps, newUses, finalStats);
  res.migratedLocations = finalStats.migratedLocations;
  res.retiredClientLocations = finalStats.retiredClientLocations;
  res.newLocations = finalStats.newLocations;
  res.patchTable = serializePatchArrays(finalArrays, layout.slots.at("patch_table").address,
                                        uint32_t(candidate.images.size()), layout.slots.at("patch_table").reserve);
  return res;
}

namespace {

json::Value readJsonFile(const fs::path &p) {
  cache::MappedFile mf(p.string());
  return json::parse(std::string_view(reinterpret_cast<const char *>(mf.bytes().data), mf.bytes().size));
}

int run() {
  std::string sourcePath = hao_req_string("source-family"), candPath = hao_req_string("candidate-family"),
              planPath = hao_req_string("plan"), allocPath = hao_req_string("allocation");
  int64_t images = hao_req_int("images"), subcaches = hao_req_int("subcaches");
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  hao_phase_t phase = {"patch-tables", "tables", HAO_UNKNOWN, 1};
  hao_plan(&phase, 1);
  hao_phase("patch-tables");
  return worker::guarded([&]() -> int {
    fs::path out = hao_out();
    require(fs::is_empty(out), "output-not-empty", out.string());
    Family source(sourcePath);
    Family candidate(candPath, cache::Contract{uint32_t(images), uint32_t(subcaches)});
    json::Value plan = readJsonFile(planPath);
    json::Value allocDoc = readJsonFile(allocPath);
    assemble::MetadataLayout layout = assemble::parseAndValidateLayout(allocDoc, candidate, plan);

    std::vector<std::unique_ptr<cache::MappedFile>> provFiles;
    std::vector<std::unique_ptr<cache::Provider>> provObjs;
    std::vector<std::pair<std::string, const cache::Image *>> provList;
    for (const auto &row : plan.at("providers").list()) {
      auto mf = std::make_unique<cache::MappedFile>(row.at("input_path").str());
      auto pr = std::make_unique<cache::Provider>(row.at("key").str(), mf->bytes(), row.at("path").str());
      require(pr->data.size == row.at("input_size").u64() &&
                  cache::Sha256::hexOf(pr->data) == row.at("input_sha256").str(),
              "provider-slice-drift", row.at("key").str());
      provList.emplace_back(row.at("path").str(), &pr->image);
      provFiles.push_back(std::move(mf));
      provObjs.push_back(std::move(pr));
    }

    PatchResult res = buildPatchTables(source, candidate, plan, layout, provList);
    source.unchanged();
    candidate.unchanged();
    worker::writeNew((out / "path-trie.bin").string(), res.pathTrie);
    worker::writeNew((out / "patch-table.bin").string(), res.patchTable);
    json::Array ptrs;
    for (const auto &e : res.pointerEdits) {
      json::Object o;
      o.set("location", e.address);
      o.set("expected_target", e.expected);
      o.set("target_value", e.target);
      o.set("encoding", e.memberAfter ? "existing_v2_member" : "fixed_unslid_literal");
      ptrs.emplace_back(std::move(o));
    }
    worker::writeNew((out / "pointer-edits.json").string(), json::dump(json::Value(std::move(ptrs))) + "\n");
    json::Object rep;
    rep.set("path_trie_sha256", cache::Sha256::hexOf(Span(res.pathTrie)));
    rep.set("patch_table_sha256", cache::Sha256::hexOf(Span(res.patchTable)));
    rep.set("pointer_edits", res.pointerEdits.size());
    rep.set("missing_count", res.missingCount);
    rep.set("migrated_locations", res.migratedLocations);
    rep.set("retired_client_locations", res.retiredClientLocations);
    rep.set("new_locations", res.newLocations);
    rep.set("own_calls_through", res.ownCallsThrough);
    rep.set("class_objects", res.classObjects);
    rep.set("cfobj2_objects", res.cfobj2Objects);
    worker::writeNew((out / "report.json").string(), json::dump(json::Value(std::move(rep))) + "\n");
    return hao_done();
  });
}

cache::Operation operation("patch-tables", run);

} // namespace
} // namespace patch
