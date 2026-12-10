// Finish the staged family, then read every output independently before the caller publishes it.
#include "core/operation.h"
#include "hao_worker.h"
#include "model.h"
#include "worker.h"
#include "write.h"

namespace {
int finishFamily() {
  namespace fs = std::filesystem;
  constexpr char base[] = "dyld_shared_cache_x86_64";
  const fs::path main = hao_req_string("family");
  const std::string exclusions = hao_req_string("exclusions");
  const auto images = hao_req_int("images"), subs = hao_req_int("subcaches");
  const auto threads = hao_req_int_or("threads", 2);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  if (!main.is_absolute() || main.filename() != base)
    return hao_stop("bad-request", "field", "family", "problem", "main-path", nullptr);
  if (images < 1 || images >= 65536 || subs < 1 || subs > 64 || threads < 1 || threads > 16)
    return hao_stop("bad-request", "field", "geometry", "problem", "range", nullptr);

  const hao_phase_t phases[] = {{"write-family", "bytes", HAO_UNKNOWN, 1},
                                {"sidecars", "images", HAO_UNKNOWN, 1}, {"verify", "bytes", HAO_UNKNOWN, 1}};
  hao_plan(phases, 3);
  return worker::guarded([&] {
    try {
      const fs::path out = hao_out();
      intake::require(fs::is_empty(out), "output-not-empty", out);
      intake::FamilyCopies copies;
      hao_phase("write-family");
      auto count = copies.copy(main.parent_path(), false);
      intake::require(count == static_cast<size_t>(subs) + 1, "subcache-count-differs", main);
      hao_phase("sidecars");
      {
        const auto [atlas, map] = sidecars::derive((out / base).string(), images, subs, exclusions);
        copies.addSidecar(std::string(base) + ".atlas", atlas);
        copies.addSidecar(std::string(base) + ".map", map);
      }
      hao_count("images", images);
      hao_phase("verify");
      auto docs = intake::inspectFamily(out, static_cast<unsigned>(threads), true);
      worker::Outputs receipt;
      for (const auto &[name, bytes] : docs)
        receipt.add(name, bytes);
      receipt.publish();
      int result = receipt.accept();
      if (result == HAO_EXIT_OK)
        copies.accept();
      return result;
    } catch (const intake::Stop &e) {
      cache::refuse(e.reason, e.path.string());
    }
  });
}
cache::Operation operation("finish-family", finishFamily);
} // namespace
