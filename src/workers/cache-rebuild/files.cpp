#include "hao_worker.h"
#include "intake.h"
#include "llvm/ADT/StringExtras.h"
#include <CommonCrypto/CommonDigest.h>
#include <algorithm>
#include <array>
#include <atomic>
#include <future>
#include <cerrno>
#include <fcntl.h>
#include <unistd.h>

namespace intake {
void require(bool ok, const char *reason, const fs::path &path) {
  if (!ok)
    throw Stop(reason, path);
}
void running() { require(!hao_stopping(), "stopped"); }
bool within(const fs::path &path, const fs::path &root) {
  auto relative = path.lexically_relative(root);
  return !relative.empty() && *relative.begin() != "..";
}
fs::path rooted(const fs::path &root, const std::string &name) {
  fs::path relative(name);
  require(relative.is_absolute() && std::find(relative.begin(), relative.end(),
                                              "..") == relative.end(),
          "virtual-path", relative);
  auto input = root / relative.relative_path();
  require(within(fs::canonical(input), root), "source-outside-view", input);
  return input;
}
std::string digest(llvm::ArrayRef<uint8_t> bytes) {
  CC_SHA256_CTX ctx;
  CC_SHA256_Init(&ctx);
  while (!bytes.empty()) {
    auto chunk = bytes.take_front(1 << 20);
    CC_SHA256_Update(&ctx, chunk.data(), chunk.size());
    bytes = bytes.drop_front(chunk.size());
  }
  uint8_t result[CC_SHA256_DIGEST_LENGTH];
  CC_SHA256_Final(result, &ctx);
  return llvm::toHex(result, true);
}
std::string dumpJson(const json::Value &value, unsigned indent, bool newline) {
  std::string out;
  llvm::raw_string_ostream os(out);
  json::OStream(os, indent).value(value);
  if (newline)
    os << '\n';
  os.flush();
  return out;
}
json::Value parseJson(llvm::StringRef bytes, const fs::path &path) {
  auto value = json::parse(bytes);
  if (!value) {
    llvm::consumeError(value.takeError());
    throw Stop("invalid-json", path);
  }
  return std::move(*value);
}
const json::Object &object(const json::Value &value, const fs::path &path) {
  auto *o = value.getAsObject();
  require(o, "expected-object", path);
  return *o;
}
std::string field(const json::Object &value, llvm::StringRef key,
                  const fs::path &path) {
  auto s = value.getString(key);
  require(s && !s->contains('\0'), "expected-string", path);
  return s->str();
}
File::File(const fs::path &name, cache::InputUse use)
    : logical(fs::absolute(name)), path(fs::canonical(name)) {
  try {
    input = std::make_unique<cache::InputFile>(path, true, use);
  } catch (const cache::Refusal &r) {
    if (r.reason == "source-changed")
      throw Stop("source-changed", path);
    throw Stop(r.reason == "source-not-a-file" ? "source-type" : "source-open", path);
  }
  size = input->size();
}
Bytes File::read(uint64_t offset, size_t length) const {
  require(offset <= size && length <= size - offset, "file-range", path);
  Bytes data(length);
  for (size_t pos = 0; pos < length;) {
    running();
    auto n = pread(input->descriptor(), data.data() + pos,
                   std::min<size_t>(length - pos, 1 << 20), offset + pos);
    if (n < 0 && errno == EINTR)
      continue;
    require(n > 0, "source-read", path);
    pos += n;
  }
  return data;
}
void File::verify() const {
  try {
    input->unchanged();
  } catch (const cache::Refusal &) {
    throw Stop("source-changed", logical);
  }
  std::error_code ec;
  require(fs::canonical(logical, ec) == path && !ec, "source-changed", logical);
}
void File::retainSource() const {
  try {
    input->retainSource();
  } catch (const cache::Refusal &) {
    throw Stop("source-changed", logical);
  }
}
void File::recordPageAudit(const std::string &hash) const {
  try {
    input->recordPageAudit(hash);
  } catch (const cache::Refusal &r) {
    throw Stop(r.reason == "audit-source-hash" ? "audit-source-hash" : "source-changed", logical);
  }
}
void File::hash() {
  try {
    std::tie(sha, sliceSha) = input->hashes(sliceOffset, sliceSize, [](uint64_t n) {
      running();
      hao_add(n);
    });
  } catch (const cache::Refusal &r) {
    throw Stop(r.reason == "source-changed" ? "source-changed" : "source-read", path);
  }
  verify();
}
std::string File::audit(const std::function<void(cache::Sha256 *)> &check) const {
  try {
    auto hash = input->audit(check);
    verify();
    return hash;
  } catch (const cache::Refusal &) {
    throw Stop("source-changed", logical);
  }
}

void hashFiles(const Files &files, unsigned threads) {
  std::atomic<size_t> next{0};
  std::atomic<bool> failed{false};
  auto hashNext = [&] {
    try {
      while (!failed) {
        auto i = next++;
        if (i >= files.size())
          return;
        hao_item(files[i]->path.filename().c_str());
        files[i]->hash();
      }
    } catch (...) {
      failed = true;
      throw;
    }
  };
  std::vector<std::future<void>> readers;
  for (unsigned i = 1; i < threads && i < files.size(); ++i)
    readers.push_back(std::async(std::launch::async, hashNext));
  hashNext();
  for (auto &reader : readers)
    reader.get();
}
json::Object File::record() const {
  return json::Object{{"path", path.string()}, {"size", size}, {"sha256", sha}};
}
} // namespace intake
