// Tests of the core on a made-up cache. With "describe DIR" it writes the fixture and prints what the core reads
// from it as JSON, for agree.py to compare with the Python readers.
#include "../edits.h"
#include "../family.h"
#include "../json.h"
#include "../macho.h"
#include "../provider.h"
#include "../slide.h"
#include "../writer.h"
#include "fixture.h"
#include <cstdio>
#include <cstdlib>
#include <functional>
#include <future>
#include <iostream>
#include <sys/stat.h>
#include <unistd.h>

using namespace cache;
namespace js = cache::json;

static int failures = 0, checks = 0;
#define CHECK(...)                                                                                               \
  do {                                                                                                                 \
    checks++;                                                                                                          \
    if (!(__VA_ARGS__)) {                                                                                                \
      failures++;                                                                                                      \
      std::fprintf(stderr, "FAILED %s:%d: %s\n", __FILE__, __LINE__, #__VA_ARGS__);                                      \
    }                                                                                                                  \
  } while (0)

// True when RUN refuses with REASON.
static bool refuses(const char *reason, const std::function<void()> &run) {
  try {
    run();
  } catch (const Refusal &r) {
    if (r.reason != reason)
      std::fprintf(stderr, "  refused with %s, expected %s\n", r.reason.c_str(), reason);
    return r.reason == reason;
  }
  std::fprintf(stderr, "  did not refuse (%s)\n", reason);
  return false;
}

static std::string scratch() {
  std::string base = getenv("TMPDIR") ? getenv("TMPDIR") : "/tmp";
  std::string pattern = base + "/cache-core.XXXXXX";
  require(mkdtemp(pattern.data()) != nullptr, "scratch");
  return pattern;
}

static void removeTree(const std::string &directory) {
  for (const char *name : {"dyld_shared_cache_x86_64", "dyld_shared_cache_x86_64.01", "libfixture.dylib", "out", "out2",
                           "fat", "plain"})
    unlink((directory + "/" + name).c_str());
  rmdir(directory.c_str());
}

static std::string cachePath(const std::string &d) { return d + "/dyld_shared_cache_x86_64"; }

static void testRunInputs(const std::string &dir) {
  const auto path = dir + "/run-input", replacement = dir + "/run-replacement";
  const std::string bytes(2 << 20, 'x');
  std::ofstream(path, std::ios::binary) << bytes;
  const auto expected = Sha256::hexOf(Span(bytes));
  auto countReads = [](const InputFile &file, const std::string &digest) {
    size_t calls = 0;
    uint64_t counted = 0;
    CHECK(file.sha256([&](uint64_t size) { ++calls; counted += size; }) == digest);
    CHECK(counted == file.size());
    return calls;
  };
  {
    RunInputs run(1);
    InputFile first(path);
    CHECK(countReads(first, expected) == 2);
    InputFile again(path);
    CHECK(first.descriptor() == again.descriptor());
    CHECK(countReads(again, expected) == 1);
    MappedFile a(path), b(path);
    CHECK(a.bytes().data == b.bytes().data);
    InputFile independent(path, true, InputUse::fresh);
    CHECK(independent.descriptor() != first.descriptor());
    CHECK(countReads(independent, expected) == 2);

    std::ofstream(replacement, std::ios::binary) << "new";
    InputFile intermediate(replacement);
    // With a one-file limit the first input was evicted; its active readers still own it.
    CHECK(InputFile(path).descriptor() != first.descriptor());
    CHECK(rename(replacement.c_str(), path.c_str()) == 0);
    CHECK(refuses("source-changed", [&] { first.sha256(); }));
    MappedFile changed(path);
    CHECK(changed.bytes().text() == "new");
    CHECK(changed.sha256() == Sha256::hexOf(Span("new")));
    CHECK(truncate(path.c_str(), 0) == 0);
    CHECK(refuses("source-changed", [&] { changed.unchanged(); }));
    CHECK(refuses("source-empty", [&] { MappedFile empty(path); }));
    CHECK(InputFile(path).sha256() == Sha256::hexOf(Span("")));
    CHECK(symlink(path.c_str(), replacement.c_str()) == 0);
    InputFile link(replacement);
    CHECK(refuses("source-open", [&] { InputFile prohibited(replacement, true); }));
    unlink(replacement.c_str());
  }
  std::ofstream(path, std::ios::binary) << bytes;
  {
    RunInputs small(8, 1 << 20);
    InputFile oversized(path);
    CHECK(InputFile(path).descriptor() != oversized.descriptor());
  }
  {
    InputFile oneShot(path), second(path);
    CHECK(oneShot.descriptor() != second.descriptor());
    CHECK(countReads(oneShot, expected) == 2);
    CHECK(countReads(oneShot, expected) == 2);
  }
  CHECK(unlink(path.c_str()) == 0);
}

static void testDigestAfterEviction(const std::string &dir) {
  const std::string name = dir + "/digest", alias = dir + "/digest-link", other = dir + "/digest-other";
  std::ofstream(name) << "first value";
  std::ofstream(other) << "other";
  CHECK(link(name.c_str(), alias.c_str()) == 0);
  RunInputs run(1);
  const auto first = Sha256::hexOf(Span("first value"));
  CHECK(InputFile(name).sha256() == first);
  InputFile(other).sha256(); // release the family's only transient descriptor
  CHECK(InputFile(name).sha256() == first);
  CHECK(InputFile(alias).sha256() == first);
  CHECK(run.stats().wholeHashes == 2 && run.stats().hashHits == 2);
  CHECK(InputFile(name, true, InputUse::fresh).sha256() == first);
  CHECK(run.stats().freshHashes == 1 && run.stats().wholeHashes == 3);

  InputFile old(alias);
  std::ofstream(name) << "other value"; // in-place, same inode and length
  CHECK(refuses("source-changed", [&] { old.sha256(); }));
  const auto changed = Sha256::hexOf(Span("other value"));
  CHECK(InputFile(alias).sha256() == changed);
  CHECK(InputFile(name).sha256() == changed);
  CHECK(run.stats().wholeHashes == 4 && run.stats().hashHits == 3);
  unlink(alias.c_str());
  unlink(name.c_str());
  unlink(other.c_str());
}

static void testProgramDescriptors(const std::string &dir) {
  const std::string a = dir + "/program-a", alias = dir + "/program-link", b = dir + "/program-b";
  std::ofstream(a) << "one";
  std::ofstream(b) << "two";
  CHECK(link(a.c_str(), alias.c_str()) == 0);
  {
    RunInputs run(1, 1, 1);
    InputFile first(a, true, InputUse::programView);
    InputFile linked(alias, true, InputUse::programView);
    // A process with a small descriptor limit can run the same reads without retaining them.
    const bool retained = run.stats().programOpenHits == 1;
    CHECK((first.descriptor() == linked.descriptor()) == retained);
    CHECK(run.stats().programFirstOpens == 1);
    CHECK(InputFile(a, true, InputUse::fresh).descriptor() != first.descriptor());
    CHECK(MappedFile(a).bytes().text() == "one");
    InputFile other(b, true, InputUse::programView);
    CHECK(InputFile(a, true, InputUse::programView).descriptor() != first.descriptor());
    CHECK(run.stats().programFirstOpens == 2);
    CHECK(run.stats().programOpens == (retained ? 3 : 4));
    std::ofstream(a) << "new";
    CHECK(refuses("source-changed", [&] { first.unchanged(); }));
    CHECK(InputFile(alias, true, InputUse::programView).sha256() == Sha256::hexOf(Span("new")));
    CHECK(run.stats().programFirstOpens == 3);
  }
  {
    RunInputs disabled(1, 1, 0);
    InputFile first(a, true, InputUse::programView), second(a, true, InputUse::programView);
    CHECK(first.descriptor() != second.descriptor());
    CHECK(disabled.stats().programOpens == 2 && disabled.stats().programFirstOpens == 1 &&
          disabled.stats().programOpenHits == 0);
  }
  unlink(alias.c_str());
  unlink(a.c_str());
  unlink(b.c_str());
}

static void testRunHashes(const std::string &dir) {
  const std::string path = dir + "/hash-input";
  std::string bytes(1 << 20, 'a');
  bytes.append(1 << 20, 'b');
  std::ofstream(path, std::ios::binary) << bytes;
  auto digest = Sha256::hexOf(Span(bytes));
  const uint64_t start = (1 << 20) - 2;
  const auto part = Sha256::hexOf(Span(bytes).sub(start, 5));
  RunInputs run;
  InputFile file(path);
  CHECK(refuses("stopped", [&] { file.sha256([](uint64_t) { refuse("stopped"); }); }));
  CHECK(run.stats().wholeHashes == 0);
  CHECK(file.hashes(start, 5, {}) == std::make_pair(digest, part));
  CHECK(file.hashes(start, 5, {}) == std::make_pair(digest, part));
  CHECK(file.hashes(start, 1, {}).second == Sha256::hexOf(Span("a")));
  file.retainSource();
  CHECK(!file.pagesVerified());
  CHECK(refuses("audit-source-hash", [&] { file.recordPageAudit("different"); }));
  CHECK(!file.pagesVerified());
  bool visited = false;
  CHECK(file.audit([&](Sha256 *whole) { visited = true; CHECK(whole == nullptr); }) == digest);
  CHECK(visited);
  file.recordPageAudit(digest);
  CHECK(file.pagesVerified());
  CHECK(refuses("audit-page-hash", [&] { file.audit([](Sha256 *) { refuse("audit-page-hash"); }); }));

  std::vector<std::future<std::string>> hashes;
  for (size_t i = 0; i < 4; ++i)
    hashes.push_back(std::async(std::launch::async, [&] { return InputFile(path).sha256(); }));
  for (auto &hash : hashes)
    CHECK(hash.get() == digest);
  InputFile fresh(path, true, InputUse::fresh);
  CHECK(!fresh.pagesVerified());
  CHECK(fresh.audit([&](Sha256 *whole) { CHECK(whole); whole->update(Span(bytes)); }) == digest);
  const auto stats = run.stats();
  CHECK(stats.opens == 2 && stats.openHits == 4 && stats.wholeHashes == 2 && stats.hashHits == 7);
  CHECK(stats.wholeBytes == 2 * bytes.size() && stats.freshHashes == 1 && stats.freshBytes == bytes.size());
  CHECK(stats.sourceHashes == 1 && stats.sourceBytes == bytes.size() && stats.sourceHashHits == 7);
  CHECK(unlink(path.c_str()) == 0);
  std::ofstream(path) << "replacement";
  CHECK(refuses("source-changed", [&] { InputFile reopened(path); }));
  CHECK(refuses("source-changed", [&] { file.pagesVerified(); }));
  unlink(path.c_str());
}

static void testChecks() {
  uint8_t bytes[] = {0xe5, 0x8e, 0x26, 0x7f, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x02};
  uint64_t at = 0;
  CHECK(uleb(Span(bytes, 3), at) == 624485 && at == 3);
  at = 3;
  CHECK(sleb(Span(bytes, 4), at) == -1);
  CHECK(refuses("uleb-overflow", [&] {
    uint64_t p = 4;
    uleb(Span(bytes, sizeof bytes), p);
  }));
  CHECK(refuses("uleb-truncated", [&] {
    uint64_t p = 0;
    uleb(Span(bytes, 2), p);
  }));
  CHECK(refuses("range-outside-input", [&] { Span(bytes, 4).sub(3, 2); }));
  CHECK(refuses("range-outside-input", [&] { Span(bytes, 4).sub(~0ull, 2); }));
  CHECK(refuses("integer-overflow", [] { add(~0ull, 1); }));
  CHECK(validUtf8("a\xc3\xa9\xe2\x82\xac\xf0\x9f\x98\x80"));
  CHECK(!validUtf8("\xc0\x80") && !validUtf8("\xed\xa0\x80") && !validUtf8("\xf4\x90\x80\x80") && !validUtf8("\xe2\x82"));
  CHECK(refuses("unterminated-string", [] { Span(std::string_view("abc")).cstring(0); }));
  CHECK(refuses("name-not-utf8", [] { Span(std::string_view("a\xff\0", 3)).cstring(0); }));
  CHECK(within(10, 5, 12, 3) && !within(10, 5, 12, 4) && !within(10, 5, ~0ull, 2));
  CHECK(hex(255) == "0xff");
}

static void testJson() {
  auto v = js::parse("{\"b\":[1,-2,18446744073709551615,true,null,1.5,1e16,\"\\u00e9\\ud83d\\ude00\\udcff\\n\"],\"a\":{}}");
  CHECK(js::dump(v, {false, true}) ==
        "{\"a\":{},\"b\":[1,-2,18446744073709551615,true,null,1.5,1e+16,\"\\u00e9\\ud83d\\ude00\\udcff\\n\"]}");
  CHECK(js::dump(v, {true, false}) == "{\n  \"b\": [\n    1,\n    -2,\n    18446744073709551615,\n    true,\n    null,\n"
                                      "    1.5,\n    1e+16,\n    \"\\u00e9\\ud83d\\ude00\\udcff\\n\"\n  ],\n  \"a\": {}\n}");
  CHECK(v.at("b").list()[2].u64() == ~0ull && v.at("b").list()[1].i64() == -2);
  CHECK(refuses("json-kind", [&] { v.at("b").list()[1].u64(); }));
  CHECK(refuses("json-key-missing", [&] { v.at("c"); }));
  CHECK(refuses("json-invalid", [] { js::parse("{\"a\":1,}"); }));
  CHECK(refuses("json-invalid", [] { js::parse("[1] 2"); }));
  CHECK(refuses("json-duplicate-key", [] { js::parse("{\"a\":1,\"a\":2}"); }));
  CHECK(refuses("json-integer-range", [] { js::parse("18446744073709551616"); }));
  {
    // The stream writes what dump writes, piece by piece.
    std::string text;
    js::Stream stream([&](std::string_view piece) { text += piece; });
    stream.beginObject();
    stream.key("a"), stream.beginObject(), stream.end();
    stream.key("b"), stream.beginArray();
    stream.number(1), stream.integer(-2), stream.string("\xc3\xa9\xff"), stream.boolean(true), stream.null();
    stream.beginArray(), stream.end();
    stream.value(js::parse("{\"z\":[1,{\"y\":2}],\"x\":null}"));
    stream.end();
    stream.end();
    stream.finish();
    CHECK(text == js::dump(js::parse("{\"b\":[1,-2,\"\\u00e9\\udcff\",true,null,[],{\"z\":[1,{\"y\":2}],\"x\":null}],\"a\":{}}")) + "\n");
    js::Stream unordered([](std::string_view) {});
    unordered.beginObject();
    unordered.key("b"), unordered.number(1);
    CHECK(refuses("json-stream-key-order", [&] { unordered.key("a"); }));
    CHECK(js::keyBefore("a", "b") && !js::keyBefore("b", "a") && js::keyBefore("\xef\xbf\xbd", "\xf0\x9f\x98\x80") &&
          js::keyBefore("\xff", "\xee\x80\x80") && !js::keyBefore("\xff", "\xc3\xa9"));
  }
  js::Value copy = v;
  copy.dict().set("a", 5);
  CHECK(v.at("a").dict().size() == 0 && copy.at("a").u64() == 5 && copy != v);
  CHECK(js::parse("[0.1, 100.0, 1e-5, 123456789012345680.0]") == js::parse("[0.1,1e2,0.00001,1.2345678901234568e17]"));
  CHECK(js::dump(js::parse("[0.1, 100.0, 1e-5, 123456789012345680.0, -0.0]"), {false, true}) ==
        "[0.1,100.0,1e-05,1.2345678901234568e+17,-0.0]");
}

static void testFamily(const std::string &d) {
  Family family(cachePath(d));
  CHECK(family.files.size() == 2 && family.images.size() == 2 && family.base == fixture::BASE);
  CHECK(family.images[1].path == "/usr/lib/libdep.dylib" && family.images[1].address == fixture::BASE + 0x11000);
  CHECK(family.aliases().size() == 3 && family.aliases().at("/usr/lib/libalias.dylib") == 1);
  CHECK(family.locate(fixture::BASE + 0x11000, 16).file == 1 && family.locate(fixture::BASE + 0x11000, 16).offset == 0x1000);
  CHECK(refuses("unmapped-cache-address", [&] { family.locate(fixture::BASE + 0x3ff8, 16); })); // across two mappings
  CHECK(refuses("unmapped-cache-address", [&] { family.read(fixture::BASE + 0x8000, 1); }));
  CHECK(refuses("unmapped-cache-address", [&] { family.read(~0ull - 3, 8); }));
  CHECK(family.imageAt(fixture::BASE + 0x1000) == 0u && !family.imageAt(fixture::BASE));
  CHECK(family.cstringAt(family.main().bytes().u32(832 + 24) + fixture::BASE) == "/usr/lib/libmain.dylib");
  family.unchanged();
  Family same(cachePath(d), Contract{2, 1});
  CHECK(same.images.size() == 2);
  CHECK(refuses("image-count-differs", [&] { Family(cachePath(d), Contract{3, 1}); }));
  CHECK(refuses("subcache-count-differs", [&] { Family(cachePath(d), Contract{2, 2}); }));

  Image dep = readCachedImage(family, family.images[1].address);
  CHECK(dep.installName == "/usr/lib/libdep.dylib" && dep.exports.at("_open").value == 0x200 && dep.dependencies.empty());
  Image main = readCachedImage(family, family.images[0].address);
  CHECK(main.dependencies.size() == 1 && main.exports.at("_again").importedName == "_puts" &&
        main.exports.at("_again").ordinal == 1 && main.exports.at("_weak").flags == 4);
  auto [trieAddress, trieSize] = cachedTrieRange(family, family.images[0].address);
  Span trie = family.read(trieAddress, trieSize);
  CHECK(trieFlags(trie, "_weak") == 4u && trieFlags(trie, "_again") == 8u && !trieFlags(trie, "_wea") &&
        !trieFlags(trie, "_weaker") && !trieFlags(trie, ""));
  CHECK(cachedCommands(family, family.images[0].address).size() == 6);
  CHECK(refuses("cached-macho", [&] { cachedCommands(family, fixture::BASE); }));

  auto slides = familySlides(family);
  CHECK(slides.size() == 1 && slides[0].file == 0 && slides[0].mapping == 1);
  const SlideInfo &slide = slides[0].info;
  std::vector<std::pair<uint64_t, uint64_t>> members;
  for (uint32_t p = 0; p < slide.pageCount; p++)
    slide.page(p, [&](uint64_t offset, uint64_t raw) { members.emplace_back(offset, slide.decode(raw)); });
  CHECK(members.size() == 2 && members[0].first == 0x10 && members[0].second == fixture::BASE + 0x1800 &&
        members[1].first == 0x30 && members[1].second == 0);
  CHECK(slide.pointer(0x10).nextDelta == 0x20);
  CHECK(slide.retarget(0x10, fixture::BASE + 0x1800, fixture::BASE + 0x2000) == (0x2000 | (uint64_t(8) << 40)));
  CHECK(refuses("slide-pointer-target-differs", [&] { slide.retarget(0x10, fixture::BASE, fixture::BASE + 8); }));
  CHECK(refuses("not-a-slide-chain-member", [&] { slide.pointer(0x18); }));
  CHECK(refuses("target-not-representable", [&] { slide.retarget(0x30, 0, fixture::BASE + (1ull << 41)); }));
  CHECK(refuses("target-encodes-as-null", [&] { slide.retarget(0x30, 0, fixture::BASE); }));
  CHECK(&slideAt(family, slides, fixture::BASE + 0x4010) == &slides[0]);
  CHECK(refuses("pointer-without-one-slide-mapping", [&] { slideAt(family, slides, fixture::BASE + 0x1000); }));

  for (auto &file : family.files) {
    SignatureInfo info = inspectSignature(file->bytes());
    CHECK(info.codeLimit == file->signatureOffset && info.pages == info.codeLimit / 4096);
  }
}

// Each change to the fixture's main file must be refused with the named reason.
static void testRefusals(const std::string &d) {
  fixture::Bytes good;
  {
    std::string other = scratch();
    fixture::family(other, &good);
    removeTree(other);
  }
  struct Case {
    const char *reason;
    std::function<void(fixture::Bytes &)> change;
  };
  const Case cases[] = {
      {"cache-architecture", [](fixture::Bytes &f) { f.b[10] = 'a'; }},
      {"cache-header-schema", [](fixture::Bytes &f) { f.u32(16, 560); }},
      {"cache-header-schema", [](fixture::Bytes &f) { f.u32(20, 9); }},
      {"signature-not-at-end", [](fixture::Bytes &f) { f.u64(48, f.b.size()); }},
      {"mapping-table-counts", [](fixture::Bytes &f) { f.u32(316, 2); }},
      {"mapping-alignment", [](fixture::Bytes &f) { f.u64(568 + 8, 0x4001); }},
      {"mapping-protection", [](fixture::Bytes &f) { f.u32(568 + 28, 7); }},
      {"mapping-slide-tables-disagree", [](fixture::Bytes &f) { f.u64(664, fixture::BASE + 0x1000); }},
      {"slide-outside-signed-region", [](fixture::Bytes &f) { f.u64(664 + 56 + 32, 0x10000); }},
      {"slide-offset-without-size", [](fixture::Bytes &f) { f.u64(664 + 24, 8); }},
      {"mappings-overlap-or-gap", [](fixture::Bytes &f) { f.u64(568 + 32, fixture::BASE + 0x3000), f.u64(664 + 56, fixture::BASE + 0x3000); }},
      {"last-mapping-not-read-only", [](fixture::Bytes &f) { f.u32(568 + 64 + 24, 3), f.u32(664 + 112 + 48, 3); }},
      {"subcache-suffix-order", [](fixture::Bytes &f) { f.b[960 + 26] = '2'; }},
      {"subcache-uuid", [](fixture::Bytes &f) { f.b[960] ^= 1; }},
      {"subcache-address", [](fixture::Bytes &f) { f.u64(960 + 16, 0x11000); }},
      {"image-identity", [](fixture::Bytes &f) { f.b[1016] = 'x'; }},
      {"duplicate-image-path", [](fixture::Bytes &f) { f.u32(832 + 32 + 24, f.b[832 + 24] | f.b[832 + 25] << 8); }},
      {"range-outside-input", [](fixture::Bytes &f) { f.u32(448, 0x7fffff00); }},
      {"image-count", [](fixture::Bytes &f) { f.u32(452, 0); }},
      {"subcache-count", [](fixture::Bytes &f) { f.u32(396, 65); }},
  };
  for (auto &c : cases) {
    fixture::Bytes changed = good;
    c.change(changed);
    fixture::save(cachePath(d), changed);
    CHECK(refuses(c.reason, [&] { Family f(cachePath(d)); }));
  }
  // Rules of the stricter contract and of the lazily read path trie.
  {
    fixture::Bytes changed = good;
    changed.u32(0x1000, 0);
    fixture::save(cachePath(d), changed);
    CHECK(refuses("image-header-missing", [&] { Family f(cachePath(d), Contract{2, 1}); }));
    changed = good;
    changed.b[960 + 30] = 1;
    fixture::save(cachePath(d), changed);
    CHECK(refuses("subcache-suffix-padding", [&] { Family f(cachePath(d), Contract{2, 1}); }));
    changed = good;
    changed.b[0x6000 + 1] = 2; // two children claimed: the second is read from the first child's bytes
    fixture::save(cachePath(d), changed);
    CHECK(refuses("path-trie-edge", [&] { Family(cachePath(d)).aliases(); }) ||
          refuses("unterminated-string", [&] { Family(cachePath(d)).aliases(); }));
    changed = good;
    changed.b[0x6000 + 15] = 0x80, changed.b[0x6000 + 16] = 0; // the prefix edge points back at the root
    fixture::save(cachePath(d), changed);
    CHECK(refuses("path-trie-cycle-or-depth", [&] { Family(cachePath(d)).aliases(); }));
    changed = good;
    changed.b[0x4011] ^= 0x40; // one signed page changed
    fixture::save(cachePath(d), changed);
    CHECK(refuses("code-page-hash", [&] { inspectSignature(Family(cachePath(d)).main().bytes()); }));
    CHECK(inspectSignature(Family(cachePath(d)).main().bytes(), false).pages == 7);
  }
  fixture::save(cachePath(d), good);
}

static void testMachO(const std::string &d) {
  fixture::Bytes lib = fixture::provider();
  Span file(lib.b.data(), lib.b.size());
  CHECK(x86Slice(file).offset == 0 && x86Slice(file).size == lib.b.size());
  Provider p("fixture", file, "/usr/lib/libfixture.dylib");
  CHECK(p.segments.size() == 3 && p.sections.size() == 3 && p.base == 0 && p.importRows.size() == 2);
  CHECK(p.importRows[1].symbol == "_open" && p.importRows[1].provider == "/usr/lib/libdep.dylib" &&
        p.importRows[1].address == 0x1028u && p.importInfo.format == "classic");
  CHECK(p.rebases.size() == 2 && p.rebases.at(0x1000) == 0x800 && p.reader.binds.at(0x1008).symbol == "_puts");
  CHECK(p.interpose.size() == 1 && p.interpose[0].field == 0x1020 && p.interpose[0].replacement == 0x808 &&
        p.interpose[0].original.symbol == "_open");
  CHECK(p.fixupFields == (std::vector<uint64_t>{0x1000, 0x1008}));
  CHECK(p.fileOffset(0x1008, 8) == 0x1008 && p.segment(0x2000).name == "__LINKEDIT");
  CHECK(refuses("provider-address-without-unique-segment", [&] { p.segment(0xff8, 16); }));
  CHECK(p.image.exports.at("_fix").value == 0x800 && p.reader.ptr(0x1000) == 0x800);
  CHECK(refuses("bound-pointer-needs-symbolic-handling", [&] { p.reader.ptr(0x1008); }));
  CHECK(refuses("provider-identity-not-canonical", [&] { Provider("fixture", file, "/usr/lib/other.dylib"); }));

  struct Case {
    const char *reason;
    std::function<void(fixture::Bytes &)> change;
  };
  const Case cases[] = {
      {"expected-x86-64-dylib-or-named-bundle", [](fixture::Bytes &f) { f.u32(12, 2); }},
      {"load-command-size", [](fixture::Bytes &f) { f.u32(36, 12); }},
      {"provider-segment-protection", [](fixture::Bytes &f) { f.u32(32 + 60, 7); }},
      {"rebase-target-outside-provider", [](fixture::Bytes &f) { f.u64(0x1000, 0x9000); }},
      {"interpose-replacement-not-code", [](fixture::Bytes &f) { f.u64(0x1020, 0x1040); }},
      {"interpose-tuple-not-rebase-and-bind", [](fixture::Bytes &f) { f.b[0x2040 + 20] = 0x30; }},
      {"chain-field-unaligned", [](fixture::Bytes &f) { f.b[0x2040 + 10] = 0x7f; }},
      {"unmapped-image-address", [](fixture::Bytes &f) { f.b[0x2040 + 9] = 0x72, f.b[0x2040 + 10] = 0x7f, f.u64(32 + 72 + 80 + 232 + 48, 0x80); }},
      {"rebase-opcode", [](fixture::Bytes &f) { f.b[0x2000] = 0x91; }},
      {"export-unmapped", [](fixture::Bytes &f) { f.b[0x2080 + 12] = 0x7f; }},
      {"dylib-use-command", [](fixture::Bytes &f) {
         for (size_t at = 32, n = 0; n < 8; n++) {
           uint32_t cmd, size;
           memcpy(&cmd, &f.b[at], 4), memcpy(&size, &f.b[at + 4], 4);
           if (cmd == 0xc)
             f.u32(at + 12, 0x1a741800);
           at += size;
         }
       }},
  };
  for (auto &c : cases) {
    fixture::Bytes changed = lib;
    c.change(changed);
    Span s(changed.b.data(), changed.b.size());
    CHECK(refuses(c.reason, [&] { Provider("fixture", s, "/usr/lib/libfixture.dylib"); }));
  }

  // A universal file with an arm64 slice and the x86_64 one.
  fixture::Bytes fat(0x4000 + lib.b.size());
  auto be = [&](size_t at, uint32_t v) { v = __builtin_bswap32(v), fat.raw(at, &v, 4); };
  be(0, 0xcafebabe), be(4, 2);
  be(8, 0x100000c), be(12, 0), be(16, 0x1000), be(20, 0x40), be(24, 12);
  be(28, 0x1000007), be(32, 3), be(36, 0x4000), be(40, static_cast<uint32_t>(lib.b.size())), be(44, 12);
  fat.raw(0x4000, lib.b.data(), lib.b.size());
  Span fatSpan(fat.b.data(), fat.b.size());
  CHECK(x86Slice(fatSpan).offset == 0x4000 && x86Slice(fatSpan).all.size() == 2);
  Provider q("fixture", fatSpan, "/usr/lib/libfixture.dylib");
  CHECK(q.containerOffset == 0x4000 && q.fixupFields == p.fixupFields);
  be(16, 0x3ff0);
  CHECK(refuses("universal-slice-alignment", [&] { x86Slice(fatSpan); }));
  be(16, 0x4000), be(24, 0);
  CHECK(refuses("universal-slices-overlap", [&] { x86Slice(fatSpan); }));
  be(16, 0x1000), be(28, 0x100000c);
  CHECK(refuses("need-one-x86-64-slice", [&] { x86Slice(Span(fat.b.data(), fat.b.size())); }));
  (void)d;
}

static void testEditsAndWriter(const std::string &d) {
  EditSet set;
  set.add({0, 0x4010, 8, 0x1800 | (uint64_t(8) << 40), 0x2000 | (uint64_t(8) << 40)});
  set.add({0, 0x4030, 8, 0, 0});
  set.add({0, 0x4030, 8, 0, 0}); // an exact repeat is one edit
  set.add({1, 0x20, 4, 0, 7});
  set.seal();
  CHECK(set.size() == 3 && set.end(0) - set.begin(0) == 2 && set.end(1) - set.begin(1) == 1 && set.begin(2) == set.end(2));
  CHECK(refuses("edit-width", [&] { set.add({0, 0, 3, 0, 0}); }));
  CHECK(refuses("edit-value-range", [&] { set.add({0, 0, 2, 0, 0x10000}); }));
  {
    EditSet clash;
    clash.add({0, 0x4010, 8, 1, 2});
    clash.add({0, 0x4014, 4, 1, 2});
    CHECK(refuses("edit-conflict", [&] { clash.seal(); }));
    EditSet twice;
    twice.add({0, 8, 4, 1, 2});
    twice.add({0, 8, 4, 1, 3});
    CHECK(refuses("edit-conflict", [&] { twice.seal(); }));
    CHECK(refuses("edits-not-sealed", [&] { twice.begin(0); }));
  }
  Family family(cachePath(d));
  set.verify(0, family.main().bytes());
  {
    EditSet wrong;
    wrong.add({0, 0x4010, 8, 5, 6});
    wrong.seal();
    CHECK(refuses("edit-expected-differs", [&] { wrong.verify(0, family.main().bytes()); }));
  }

  // The main file again: the same bytes, one retargeted pointer, an overlay in its padding, a fresh UUID.
  const CacheFile &main = family.main();
  uint64_t limit = main.signatureOffset;
  std::string zeros(16, '\0'), note = "made up";
  auto build = [&](Content &content) {
    content.source(0, main.bytes().sub(0, limit));
    content.overlay(88, Span(zeros));
    content.overlay(0x6800, Span(note));
    content.edits(set, 0);
    content.seal();
  };
  Content content(limit);
  build(content);
  WriteOptions one, many;
  one.threads = 1, many.threads = 16;
  uint64_t counted = 0;
  one.wrote = [&](uint64_t n) { counted += n; };
  Written a = writeSigned(d + "/out", content, "com.example.fixture", 0x4000, one);
  Written b = writeSigned(d + "/out2", content, "com.example.fixture", 0x4000, many);
  CHECK(a.sha256 == b.sha256 && a.size == limit + main.signatureSize && counted == a.size && a.uuid == b.uuid);
  CHECK(refuses("cannot-write", [&] { writeSigned(d + "/out", content, "com.example.fixture", 0x4000, one); }));
  {
    MappedFile out(d + "/out");
    CHECK(Sha256::hexOf(out.bytes()) == a.sha256);
    SignatureInfo info = inspectSignature(out.bytes());
    CHECK(info.cdhash == a.cdhash && info.identifier == "com.example.fixture" && info.textSize == 0x4000);
    CHECK(!std::memcmp(out.bytes().at(88, 16), a.uuid.data(), 16) && !out.bytes().sub(88, 16).equals(main.bytes().sub(88, 16)));
    CHECK(out.bytes().u64(0x4010) == (0x2000 | (uint64_t(8) << 40)) && out.bytes().sub(0x6800, 7).text() == "made up");
    // Everything else is the source.
    uint64_t different = 0;
    for (uint64_t i = 0; i < limit; i++)
      different += out.bytes().data[i] != main.bytes().data[i];
    CHECK(different <= 16 + 2 + 7);
  }
  {
    Content unset(limit); // the UUID is still there
    unset.source(0, main.bytes().sub(0, limit));
    unset.seal();
    CHECK(refuses("signing-needs-unset-uuid-and-exact-extent",
                  [&] { writeSigned(d + "/plain", unset, "com.example.fixture", 0x4000); }));
    CHECK(access((d + "/plain").c_str(), F_OK) != 0);
    Content twice(limit);
    twice.source(0, main.bytes().sub(0, limit));
    twice.source(0x1000, main.bytes().sub(0, 16));
    CHECK(refuses("content-pieces-overlap", [&] { twice.seal(); }));
    CHECK(refuses("content-outside-limit", [&] { twice.overlay(limit - 1, Span(note)); }));
    WriteOptions stop;
    stop.stopping = [] { return true; };
    CHECK(refuses("stopped", [&] { writeSigned(d + "/plain", content, "com.example.fixture", 0x4000, stop); }));
    CHECK(access((d + "/plain").c_str(), F_OK) != 0);
    EditSet stale;
    stale.add({0, 0x6800, 4, 1, 2}); // expects what the overlay does not hold
    stale.seal();
    Content bad(limit);
    bad.source(0, main.bytes().sub(0, limit));
    bad.overlay(88, Span(zeros));
    bad.edits(stale, 0);
    bad.seal();
    CHECK(refuses("edit-expected-differs", [&] { writeSigned(d + "/plain", bad, "com.example.fixture", 0x4000, many); }));
    CHECK(access((d + "/plain").c_str(), F_OK) != 0);
    Written plain = writePlain(d + "/plain", content);
    CHECK(plain.size == limit);
  }
}

// ---- describe: what the core reads, for the comparison with Python --------------------------------------------

static js::Value exportsJson(const Exports &exports) {
  js::Object o;
  for (auto &[name, e] : exports)
    o.set(name, js::Array{e.flags, e.value, e.ordinal, e.importedName, e.extra});
  return o;
}

static js::Value imageJson(const Image &image) {
  js::Object o;
  o.set("install_name", image.installName);
  js::Array deps;
  for (auto &dep : image.dependencies)
    deps.push_back(js::Array{dep.path, dep.command, dep.useFlags ? js::Value(*dep.useFlags) : js::Value()});
  o.set("dependencies", std::move(deps));
  o.set("exports", exportsJson(image.exports));
  return o;
}

static js::Value describe(const std::string &d) {
  js::Object out;
  Family family(cachePath(d), Contract{2, 1});
  js::Array images, files, slides, signatures;
  js::Object aliases, cached;
  for (auto &image : family.images) {
    images.push_back(js::Array{image.path, image.address});
    cached.set(image.path, imageJson(readCachedImage(family, image.address)));
  }
  for (auto &[path, index] : family.aliases())
    aliases.set(path, index);
  for (auto &file : family.files) {
    js::Array mappings;
    for (auto &m : file->mappings)
      mappings.push_back(js::Array{m.address, m.size, m.offset, m.maximum, m.initial});
    js::Object f;
    f.set("name", file->name()), f.set("header", file->headerSize), f.set("mappings", std::move(mappings));
    f.set("signature_offset", file->signatureOffset), f.set("signature_size", file->signatureSize);
    files.push_back(std::move(f));
    SignatureInfo info = inspectSignature(file->bytes());
    js::Object s;
    s.set("identifier", info.identifier), s.set("code_limit", info.codeLimit), s.set("signature_size", info.signatureSize);
    s.set("text_size", info.textSize), s.set("pages", info.pages), s.set("cdhash", info.cdhash);
    signatures.push_back(std::move(s));
  }
  for (auto &slide : familySlides(family)) {
    js::Array members;
    for (uint32_t p = 0; p < slide.info.pageCount; p++)
      slide.info.page(p, [&](uint64_t offset, uint64_t raw) {
        members.push_back(js::Array{offset, raw, slide.info.decode(raw)});
      });
    js::Object s;
    s.set("file", family.files[slide.file]->name());
    s.set("address", family.files[slide.file]->mappings[slide.mapping].address), s.set("members", std::move(members));
    slides.push_back(std::move(s));
  }
  out.set("images", std::move(images)), out.set("aliases", std::move(aliases)), out.set("files", std::move(files));
  out.set("cached", std::move(cached)), out.set("slides", std::move(slides)), out.set("signatures", std::move(signatures));

  MappedFile lib(d + "/libfixture.dylib");
  Provider p("fixture", lib.bytes(), "/usr/lib/libfixture.dylib");
  js::Object provider;
  provider.set("image", imageJson(p.image));
  js::Array segments, sections, rows, commands, linkedit, interpose, fields;
  js::Object rebases, binds;
  for (auto &s : p.segments)
    segments.push_back(js::Array{s.index, s.name, s.commandOffset, s.address, s.size, s.fileOffset, s.fileSize, s.maximum, s.initial});
  for (auto &s : p.sections)
    sections.push_back(js::Array{s.index, s.segment, s.name, s.address, s.size, s.offset, s.flags, s.alignment, s.commandOffset});
  for (auto &r : p.importRows)
    rows.push_back(js::Array{r.symbol, r.ordinal, r.provider, r.weak, r.lazy, r.addend, r.bindType, r.source,
                             r.address ? js::Value(*r.address) : js::Value(),
                             r.tableIndex ? js::Value(*r.tableIndex) : js::Value()});
  for (auto &c : p.commands)
    commands.push_back(js::Array{c.command, c.offset, c.size});
  for (auto &l : p.linkedit)
    linkedit.push_back(js::Array{l.kind, l.offset, l.size});
  for (auto &[field, target] : p.rebases)
    rebases.set(std::to_string(field), target);
  for (auto &[field, b] : p.reader.binds)
    binds.set(std::to_string(field), js::Array{b.symbol, b.provider, b.addend, b.weakImport});
  for (auto &t : p.interpose)
    interpose.push_back(js::Array{t.field, t.replacement, t.original.symbol});
  for (uint64_t f : p.fixupFields)
    fields.push_back(f);
  provider.set("segments", std::move(segments)), provider.set("sections", std::move(sections));
  provider.set("imports", std::move(rows)), provider.set("commands", std::move(commands));
  provider.set("linkedit", std::move(linkedit)), provider.set("rebases", std::move(rebases));
  provider.set("binds", std::move(binds)), provider.set("interpose", std::move(interpose));
  provider.set("fixup_fields", std::move(fields)), provider.set("split", p.split.format);
  provider.set("import_format", p.importInfo.format), provider.set("base", p.base);
  out.set("provider", std::move(provider));
  return out;
}

// What the core reads from a real family, in the shape of the producer's source-audit.json plus image counts.
static js::Value survey(const std::string &path) {
  Family family(path);
  js::Array signatures, slides;
  for (auto &file : family.files) {
    SignatureInfo info = inspectSignature(file->bytes());
    js::Object s, row;
    s.set("identifier", info.identifier), s.set("code_limit", info.codeLimit), s.set("signature_size", info.signatureSize);
    s.set("text_size", info.textSize), s.set("pages", info.pages), s.set("cdhash", info.cdhash);
    row.set("path", file->file.path), row.set("signature", std::move(s));
    signatures.push_back(std::move(row));
  }
  for (auto &slide : familySlides(family)) {
    uint64_t members = 0;
    for (uint32_t p = 0; p < slide.info.pageCount; p++)
      slide.info.page(p, [&](uint64_t, uint64_t) { members++; });
    const Mapping &m = family.files[slide.file]->mappings[slide.mapping];
    js::Object row;
    row.set("file", family.files[slide.file]->file.path), row.set("address", m.address), row.set("size", m.size);
    row.set("chain_members", members);
    slides.push_back(std::move(row));
  }
  uint64_t exports = 0, dependencies = 0, reexports = 0;
  Sha256 names;
  js::Array refused;
  for (auto &image : family.images) {
    Image read;
    try {
      read = readCachedImage(family, image.address);
    } catch (const Refusal &) {
      refused.push_back(image.path);
      continue;
    }
    require(read.installName == image.path || family.aliases().count(read.installName), "survey-install-name");
    dependencies += read.dependencies.size();
    for (auto &[name, e] : read.exports) {
      exports++, reexports += (e.flags & 8) != 0;
      names.update(name.data(), name.size() + 1);
    }
  }
  js::Object out;
  out.set("signatures", std::move(signatures)), out.set("slides", std::move(slides));
  out.set("images", family.images.size()), out.set("aliases", family.aliases().size());
  out.set("exports", exports), out.set("reexports", reexports), out.set("dependencies", dependencies);
  out.set("export_names_sha256", names.hex()), out.set("refused", std::move(refused));
  return out;
}

int main(int argc, char **argv) {
  try {
    if (argc == 3 && std::string(argv[1]) == "survey") {
      std::cout << js::dump(survey(argv[2])) << "\n";
      return 0;
    }
    if (argc == 3 && std::string(argv[1]) == "describe") {
      std::string d = argv[2];
      fixture::family(d);
      fixture::save(d + "/libfixture.dylib", fixture::provider());
      std::cout << js::dump(describe(d)) << "\n";
      return 0;
    }
    std::string d = scratch();
    fixture::family(d);
    testChecks();
    testRunInputs(d);
    testRunHashes(d);
    testDigestAfterEviction(d);
    testProgramDescriptors(d);
    testJson();
    testFamily(d);
    testRefusals(d);
    testMachO(d);
    testEditsAndWriter(d);
    removeTree(d);
  } catch (const std::exception &e) {
    std::fprintf(stderr, "unexpected: %s\n", e.what());
    return 1;
  }
  std::printf("%d checks, %d failed\n", checks, failures);
  return failures ? 1 : 0;
}
