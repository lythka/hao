#include "core/family.h"
#include "core/macho.h"
#include "core/operation.h"
#include "hao_worker.h"
#include "intake.h"
#include "worker.h"
#include "llvm/Support/FormatVariadic.h"
#include "llvm/Support/JSON.h"
#include <algorithm>
#include <tuple>

namespace {
int run() {
  std::string path = hao_req_string("candidate");
  auto images = hao_req_int("images"), subcaches = hao_req_int("subcaches");
  auto threads = hao_req_int_or("threads", 1);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  if (images < 1 || images >= 65536)
    return hao_stop("bad-request", "field", "images", "problem", "range",
                    nullptr);
  if (subcaches < 1 || subcaches > 64)
    return hao_stop("bad-request", "field", "subcaches", "problem", "range",
                    nullptr);
  if (threads < 1 || threads > 16)
    return hao_stop("bad-request", "field", "threads", "problem", "range",
                    nullptr);
  const hao_phase_t phase = {"objc-image-order", "bytes", HAO_UNKNOWN, 1};
  hao_plan(&phase, 1);
  hao_phase(phase.id);
  return worker::guarded([&] {
    cache::Family family(path,
                         cache::Contract{static_cast<uint32_t>(images),
                                         static_cast<uint32_t>(subcaches)});
    using namespace llvm::json;
    std::vector<std::tuple<uint64_t, std::string, uint64_t>> order;
    Object imageMap;
    for (const auto &image : family.images) {
      worker::running();
      imageMap[image.path] = image.address;
      bool seen = false;
      for (const auto &section :
           cache::sectionsOf(cache::cachedCommands(family, image.address))) {
        if (section.segment.compare(0, 6, "__DATA") ||
            section.name != "__objc_imageinfo")
          continue;
        cache::require(!seen && section.size == 8, "objc-imageinfo-shape",
                       [&] { return image.path; });
        order.emplace_back(image.address, image.path, section.address);
        seen = true;
      }
    }
    std::sort(order.begin(), order.end());
    cache::require(!order.empty() && order.size() < 65536, "objc-header-count");
    Array identities, pins;
    uint64_t last = 0;
    for (const auto &[address, name, info] : order) {
      cache::require(address > last, "objc-image-order");
      identities.push_back(Array{address, name, info});
      last = address;
    }
    uint64_t total = 0;
    for (const auto &file : family.files)
      total = cache::add(total, file->file.size());
    cache::require(total <= INT64_MAX, "objc-family-size");
    hao_total(total);
    // Stream hashes separately so scanning every byte does not make every mapped cache page resident.
    for (const auto &file : family.files) {
      try {
        intake::File stream(file->file.path);
        stream.hash();
        stream.verify();
        pins.push_back(stream.record());
      } catch (const intake::Stop &e) {
        cache::refuse(e.reason, e.path.string());
      }
    }
    family.unchanged();
    Object result{{"identities", std::move(identities)},
                  {"pins", std::move(pins)},
                  {"images", std::move(imageMap)}};
    worker::Outputs output;
    output.add("objc-image-order.json",
               llvm::formatv("{0:2}\n", Value(std::move(result))).str());
    output.publish();
    hao_count("images", order.size());
    return output.accept();
  });
}
cache::Operation operation("objc-image-order", run);
} // namespace
