// The views of the image's volumes, as run_loaders.FilesystemViews resolves a path in them.
#include "loaders.h"
#include <algorithm>
#include <climits>
#include <cstring>
#include <set>
#include <fcntl.h>
#include <sys/stat.h>
#include <unistd.h>

namespace loaders {
namespace {
using intake::require;

bool under(const std::string &path, const std::string &prefix) {
  return path == prefix || path.compare(0, prefix.size() + 1, prefix + "/") == 0;
}
std::vector<std::string> split(const std::string &s) {
  std::vector<std::string> parts;
  size_t at = 0;
  for (;;) {
    auto end = s.find('/', at);
    parts.push_back(s.substr(at, end - at));
    if (end == std::string::npos)
      return parts;
    at = end + 1;
  }
}
std::string strip(const std::string &s) { return s.substr(std::min(s.find_first_not_of('/'), s.size())); }
// posixpath.dirname
std::string dirname(const std::string &p) {
  auto cut = p.rfind('/') + 1;
  auto head = p.substr(0, cut);
  if (!head.empty() && head.find_first_not_of('/') != std::string::npos)
    head.erase(head.find_last_not_of('/') + 1);
  return head;
}
struct Candidate {
  std::string view, relative, base;
  size_t strip;
};
} // namespace

std::string normalize(const std::string &path) {
  require(!path.empty() && path[0] == '/', "views-relative-path", path);
  std::vector<std::string> parts;
  for (auto &part : split(path)) {
    if (part.empty() || part == ".")
      continue;
    if (part == "..") {
      if (!parts.empty())
        parts.pop_back();
    } else
      parts.push_back(part);
  }
  std::string result = path.compare(0, 2, "//") == 0 && path.compare(0, 3, "///") != 0 ? "//" : "/";
  for (size_t i = 0; i < parts.size(); ++i)
    result += (i ? "/" : "") + parts[i];
  return result;
}

Views::Views(const std::map<std::string, std::string> &given) {
  for (const auto &[view, path] : given) {
    std::error_code error;
    auto root = fs::canonical(path, error);
    require(!error && fs::is_directory(root), "views-not-a-directory", path);
    roots[view] = root;
  }
  require(roots.count("system"), "views-missing", "system");
  auto table = roots["system"] / "usr/share/firmlinks";
  require(fs::is_regular_file(table), "views-firmlinks-missing", table);
  auto text = cache::readFile(table.string(), 1 << 20);
  std::set<std::string> seen;
  size_t at = 0;
  while (at < text.size()) {
    auto end = text.find('\n', at);
    auto line = text.substr(at, end == std::string::npos ? std::string::npos : end - at);
    at = end == std::string::npos ? text.size() : end + 1;
    if (line.empty() || line[0] == '#')
      continue;
    auto tab = line.find('\t');
    require(tab != std::string::npos && line.find('\t', tab + 1) == std::string::npos, "views-firmlinks", table);
    auto prefix = "/" + strip(line.substr(0, tab)), target = strip(line.substr(tab + 1));
    auto parts = split(prefix), targets = split(target);
    require(!target.empty() && std::count(parts.begin(), parts.end(), "..") == 0 &&
                std::count(targets.begin(), targets.end(), "..") == 0,
            "views-firmlinks", table);
    require(seen.insert(prefix).second, "views-firmlinks", table);
    firmlinks.emplace_back(prefix, target);
  }
  std::stable_sort(firmlinks.begin(), firmlinks.end(),
                   [](const auto &a, const auto &b) { return a.first.size() > b.first.size(); });
}

std::optional<fs::path> Views::resolve(std::string logical) const {
  require(!logical.empty() && logical[0] == '/' && logical.find_first_of("\t\n") == std::string::npos,
          "views-unsafe-path", logical);
  auto candidates = [&](const std::string &path) {
    static const std::pair<const char *, const char *> fixed[] = {
        {"/System/Cryptexes/OS", "os"}, {"/System/Cryptexes/App", "app"},
        {"/System/Volumes/Preboot/Cryptexes/OS", "os"}, {"/System/Volumes/Preboot/Cryptexes/App", "app"},
        {"/System/Volumes/Data", "data"}};
    for (const auto &[prefix, view] : fixed)
      if (under(path, prefix))
        return std::vector<Candidate>{{view, strip(path.substr(strlen(prefix))), prefix, 0}};
    for (const auto &[prefix, target] : firmlinks)
      if (under(path, prefix))
        return std::vector<Candidate>{{"data", target + path.substr(prefix.size()), prefix, split(target).size()}};
    std::vector<Candidate> all;
    for (const char *view : {"system", "os", "app"})
      all.push_back({view, strip(path), "", 0});
    return all;
  };
  logical = normalize(logical);
  std::set<std::string> visited;
  for (int depth = 0; depth < 40; ++depth) {
    require(visited.insert(logical).second, "views-link-cycle", logical);
    std::optional<std::string> redirect;
    std::vector<std::string> missing;
    for (const auto &c : candidates(logical)) {
      auto root = roots.find(c.view);
      if (root == roots.end()) {
        missing.push_back(c.view);
        continue;
      }
      auto physical = root->second;
      auto parts = split(c.relative);
      bool absent = false;
      for (size_t i = 0; i < parts.size() && !absent && !redirect; ++i) {
        if (parts[i].empty() || parts[i] == ".")
          continue;
        require(parts[i] != "..", "views-parent-component", logical);
        physical /= parts[i];
        struct stat st;
        if (lstat(physical.c_str(), &st) != 0) {
          require(errno == ENOENT || errno == ENOTDIR, "views-unreadable", physical);
          absent = true;
          break;
        }
        if (S_ISLNK(st.st_mode)) {
          require(i >= c.strip, "views-link-in-firmlink", physical);
          std::string link(PATH_MAX, '\0');
          auto n = readlink(physical.c_str(), link.data(), link.size());
          require(n > 0, "views-unreadable", physical);
          link.resize(n);
          std::string virt = c.base + "/", rest;
          for (size_t j = c.strip; j <= i; ++j)
            virt += (j > c.strip ? "/" : "") + parts[j];
          for (size_t j = i + 1; j < parts.size(); ++j)
            rest += (j > i + 1 ? "/" : "") + parts[j];
          std::string joined = link[0] == '/' ? link : (dirname(virt).empty() || dirname(virt).back() == '/' ? dirname(virt) + link : dirname(virt) + "/" + link);
          if (!rest.empty())
            joined += joined.back() == '/' ? rest : "/" + rest;
          redirect = normalize(joined);
        }
      }
      if (redirect)
        break;
      if (absent)
        continue;
      struct stat st;
      if (stat(physical.c_str(), &st) == 0 && S_ISREG(st.st_mode)) {
        std::error_code error;
        auto real = fs::canonical(physical, error);
        require(!error && intake::within(real, root->second), "views-escape", physical);
        return physical;
      }
    }
    if (!redirect) {
      require(missing.empty(), "views-missing", logical);
      return std::nullopt;
    }
    logical = *redirect;
  }
  intake::require(false, "views-link-depth", logical);
  return std::nullopt;
}

bool hasX86_64(cache::Span head) {
  if (head.size < 8)
    return false;
  auto magic = head.be32(0);
  if (magic == 0xcafebabe || magic == 0xcafebabf) {
    auto count = head.be32(4);
    require(count < 64, "program-fat-header");
    unsigned width = magic == 0xcafebabe ? 20 : 32;
    for (uint32_t i = 0; i < count; ++i)
      if (head.be32(8 + i * width) == 0x01000007)
        return true;
    return false;
  }
  return magic == 0xcffaedfe && head.u32(4) == 0x01000007;
}

std::optional<std::array<uint8_t, 16>> x86_64Uuid(const fs::path &path) {
  try {
    cache::MappedFile file(path.string());
    auto data = file.bytes();
    std::optional<uint64_t> off;
    auto magic = data.be32(0);
    if (magic == 0xcafebabe || magic == 0xcafebabf) {
      auto count = std::min<uint32_t>(data.be32(4), 64);
      for (uint32_t i = 0; i < count; ++i) {
        if (magic == 0xcafebabe && data.be32(8 + i * 20) == 0x01000007)
          off = data.be32(8 + i * 20 + 8);
        else if (magic == 0xcafebabf && data.be32(8 + i * 32) == 0x01000007)
          off = data.be64(8 + i * 32 + 8);
      }
    } else if (data.u32(0) == 0xfeedfacf && data.u32(4) == 0x01000007)
      off = 0;
    if (!off)
      return std::nullopt;
    auto ncmds = data.u32(*off + 16);
    uint64_t at = *off + 32;
    for (uint32_t i = 0; i < ncmds; ++i) {
      auto cmd = data.u32(at), size = data.u32(at + 4);
      if (cmd == 0x1b) {
        std::array<uint8_t, 16> uuid;
        std::memcpy(uuid.data(), data.at(at + 8, 16), 16);
        return uuid;
      }
      cache::require(size > 0, "macho-command");
      at += size;
    }
  } catch (const cache::Refusal &) {
  }
  return std::nullopt;
}
} // namespace loaders
