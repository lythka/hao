#include "../intake.h"
#include "hao_worker.h"
#include <array>
#include <zlib.h>

namespace intake {
namespace {
class Gzip {
  z_stream stream{};
  gz_header header{};
  std::array<char, 64 * 1024> buffer;

public:
  std::string compressed;
  Gzip() {
    require(deflateInit2(&stream, 6, Z_DEFLATED, MAX_WBITS + 16, 8, Z_DEFAULT_STRATEGY) == Z_OK,
            "gzip-init");
    header.os = 255; // Match gzip.GzipFile's portable header, without time or filename.
    if (deflateSetHeader(&stream, &header) != Z_OK) {
      deflateEnd(&stream);
      throw Stop("gzip-header", {});
    }
  }
  ~Gzip() { deflateEnd(&stream); }
  void feed(Bytes &bytes, bool finish) {
    stream.avail_in = bytes.size();
    stream.next_in = bytes.data();
    do {
      running();
      stream.next_out = reinterpret_cast<Bytef *>(buffer.data());
      stream.avail_out = buffer.size();
      int result = deflate(&stream, finish ? Z_FINISH : Z_NO_FLUSH);
      require(result == Z_OK || result == Z_STREAM_END, "gzip-deflate");
      compressed.append(buffer.data(), buffer.size() - stream.avail_out);
      if (result == Z_STREAM_END) return;
    } while (finish || stream.avail_in);
  }
};
}
std::map<std::string, std::string> preserveRecipes(const fs::path &path) {
  File recipe(path);
  auto runtimePath = path.parent_path() / "runtime/recipe.json";
  std::unique_ptr<File> runtime;
  if (fs::is_regular_file(runtimePath)) runtime = std::make_unique<File>(runtimePath);
  hao_total(recipe.size + (runtime ? runtime->size : 0));
  Gzip gzip;
  for (uint64_t pos = 0; pos < recipe.size;) {
    auto block = recipe.read(pos, std::min<uint64_t>(1 << 20, recipe.size - pos));
    gzip.feed(block, false);
    pos += block.size();
    hao_add(block.size());
  }
  Bytes empty;
  gzip.feed(empty, true);
  recipe.verify();
  std::map<std::string, std::string> output;
  output.emplace("swift-recipe.json.gz", std::move(gzip.compressed));
  if (runtime) {
    auto bytes = runtime->read(0, runtime->size);
    runtime->verify();
    output["swift-runtime-recipe.json"].assign(bytes.begin(), bytes.end());
    hao_add(bytes.size());
  }
  return output;
}
}
