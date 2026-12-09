#include "../worker.h"
#include "emit.h"
#include <unistd.h>
#include "hao_worker.h"
#include <algorithm>
#include <thread>

namespace emit {

using cache::refuse;
using cache::require;

uint8_t *Bytes::at(uint64_t offset, uint64_t length) {
  require(cache::within(0, b.size(), offset, length), "emit-write-outside-file");
  return b.data() + offset;
}

void Bytes::put(uint64_t offset, Span bytes) {
  uint8_t *to = at(offset, bytes.size);
  if (bytes.size)
    std::memcpy(to, bytes.data, bytes.size);
}

void Bytes::zero(uint64_t offset, uint64_t length) {
  uint8_t *to = at(offset, length);
  if (length)
    std::memset(to, 0, length);
}

void Bytes::u8(uint64_t offset, uint64_t value) {
  require(value <= 0xff, "plan-value-range");
  *at(offset, 1) = static_cast<uint8_t>(value);
}

void Bytes::u32(uint64_t offset, uint64_t value) {
  require(value <= 0xffffffffull, "plan-value-range");
  uint32_t narrow = static_cast<uint32_t>(value);
  std::memcpy(at(offset, 4), &narrow, 4);
}

uint64_t field(const json::Value &value, unsigned width) {
  require(value.isInteger(), "plan-value-range");
  if (value.kind() == json::Value::Int)
    require(value.i64() >= 0, "plan-value-range");
  uint64_t v = value.u64();
  require(width == 8 || v < (1ull << (8 * width)), "plan-value-range");
  return v;
}

uint64_t slid(uint64_t value, int64_t slide) {
  __int128 sum = static_cast<__int128>(value) + slide;
  require(sum >= 0 && sum <= static_cast<__int128>(UINT64_MAX), "plan-value-range");
  return static_cast<uint64_t>(sum);
}

bool Cancel::operator()(size_t index) const { return hao_stopping() || index > failed.load(); }

void parallel(size_t count, unsigned threads, const std::function<void(size_t, const Cancel &)> &each) {
  std::atomic<size_t> next{0};
  Cancel cancel;
  std::vector<std::exception_ptr> errors(count);
  auto loop = [&] {
    while (true) {
      size_t i = next++;
      if (i >= count || i > cancel.failed.load())
        break;
      try {
        worker::running();
        each(i, cancel);
      } catch (...) {
        errors[i] = std::current_exception();
        size_t seen = cancel.failed.load();
        while (i < seen && !cancel.failed.compare_exchange_weak(seen, i)) {
        }
      }
    }
  };
  std::vector<std::thread> pool;
  for (unsigned t = 1; t < threads && t < count; t++)
    pool.emplace_back(loop);
  loop();
  for (auto &t : pool)
    t.join();
  // A task that gave up because an earlier one failed says "stopped"; the earlier failure is the one to report.
  for (size_t i = 0; i < count; i++)
    if (errors[i])
      std::rethrow_exception(errors[i]);
}

std::vector<cache::PageHash> pageHashes(Span bytes, unsigned threads, const std::function<void(uint64_t)> &step) {
  const uint64_t page = 4096, window = 4 << 20;
  require(bytes.size % page == 0, "signature-code-limit");
  std::vector<cache::PageHash> hashes(bytes.size / page);
  size_t windows = static_cast<size_t>((bytes.size + window - 1) / window);
  parallel(windows, threads, [&](size_t w, const Cancel &) {
    uint64_t begin = w * window, end = std::min(bytes.size, begin + window);
    for (uint64_t at = begin; at < end; at += page)
      hashes[at / page] = cache::Sha256::of(bytes.sub(at, page));
    if (step)
      step(end - begin);
  });
  return hashes;
}

Made::~Made() {
  if (!taken)
    for (auto &path : paths)
      unlink(path.c_str());
}

} // namespace emit
