// The image/segment inventory used by the external atlas and map.
#include "core/macho.h"
#include "core/operation.h"
#include "hao_worker.h"
#include "model.h"
#include "worker.h"
#include "llvm/Support/FormatVariadic.h"
#include "llvm/Support/JSON.h"
#include <algorithm>

namespace {
using llvm::json::Array;
using llvm::json::Object;
using llvm::json::Value;

Object segment(const cache::Family &family, const cache::LoadCommand &command) {
  const auto &data = command.raw;
  auto vm = data.u64(24), size = data.u64(32), offset = data.u64(40),
       fileSize = data.u64(48);
  auto maximum = data.u32(56), initial = data.u32(60), sections = data.u32(64),
       flags = data.u32(68);
  cache::require(data.size == 72 + uint64_t(sections) * 80 &&
                     fileSize <= size && !(initial & ~maximum),
                 "sidecar-segment-geometry");
  auto rawName = data.sub(8, 16);
  auto name = rawName.cstring(0);
  cache::require(!name.empty() && std::all_of(name.begin(), name.end(),
                                              [](unsigned char c) {
                                                return c >= 32 && c < 127;
                                              }),
                 "sidecar-segment-name");
  if (fileSize)
    cache::require(family.locate(vm, fileSize).offset == offset,
                   "sidecar-segment-offset");
  if (size)
    family.locate(vm, size);
  uint32_t perm = maximum;
  if (family.main().headerSize != 568)
    perm = name == "__TEXT" ? 5 : name == "__LINKEDIT" ? 1 : 3;
  return Object{{"name", std::string(name)},
                {"padr", vm},
                {"size", size},
                {"foff", offset},
                {"fsze", fileSize},
                {"perm", perm},
                {"maximum", maximum},
                {"initial", initial},
                {"sections", sections},
                {"flags", flags},
                {"raw_name", cache::hexBytes(rawName.data, 16)},
                {"command", command.where}};
}

} // namespace
namespace sidecars {
llvm::json::Object imageRecord(const cache::Family &family,
                               const cache::ImageEntry &image) {
  Array segments;
  std::string uuid;
  for (const auto &command : cache::cachedCommands(family, image.address)) {
    if (command.cmd == cache::LC_UUID) {
      cache::require(uuid.empty() && command.raw.size == 24,
                     "sidecar-image-uuid");
      uuid = cache::hexBytes(command.raw.at(8, 16), 16);
    } else if (command.cmd == cache::LC_SEGMENT_64) {
      segments.push_back(segment(family, command));
    }
  }
  cache::require(!uuid.empty() && !segments.empty(), "sidecar-image-identity");
  Object row{{"segs", std::move(segments)},
             {"name", image.path},
             {"padr", image.address},
             {"uuid", uuid}};
  if (family.main().headerSize == 568) {
    auto cpu = family.read(image.address, 12);
    row["cput"] = (uint64_t(cpu.u32(4)) << 32) | cpu.u32(8);
  }
  return row;
}
} // namespace sidecars
namespace {
int run() {
  std::string main = hao_req_string("family");
  auto count = hao_req_int("images"), subcaches = hao_req_int("subcaches");
  auto threads = hao_req_int_or("threads", 1);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  if (count < 1 || count >= 65536 || subcaches < 1 || subcaches > 64 ||
      threads < 1 || threads > 16)
    return hao_stop("bad-request", "field", "geometry", "problem", "range",
                    nullptr);
  const hao_phase_t phase = {"sidecars", "images", count, 1};
  hao_plan(&phase, 1);
  hao_phase(phase.id);
  return worker::guarded([&] {
    cache::Family family(main,
                         cache::Contract{static_cast<uint32_t>(count),
                                         static_cast<uint32_t>(subcaches)});
    Array images;
    for (const auto &image : family.images) {
      worker::running();
      images.push_back(sidecars::imageRecord(family, image));
      hao_add(1);
    }
    family.unchanged();
    worker::Outputs out;
    out.add("images.json",
            llvm::formatv("{0}", Value(std::move(images))).str());
    out.publish();
    hao_count("images", count);
    return out.accept();
  });
}
cache::Operation operation("sidecar-images", run);
} // namespace
