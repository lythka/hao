// What every operation of the worker needs from its surroundings: turning a refusal into the worker's stop, and
// publishing result files so that nothing appears in the output folder before it is complete.
#pragma once
#include "core/check.h"
#include "core/files.h"
#include <mutex>
#include <functional>
#include <string>
#include <sys/types.h>
#include <vector>

namespace worker {

// Throws cache::Refusal("stopped") once the app has closed standard input.
void running();

struct ProcessResult {
  int code = -1;
  std::string out, err;
};

// Runs ARGV in its own process group, polling hao_stopping() while draining stdout and stderr.
// A stop kills the child's process group before throwing cache::Refusal("stopped").
ProcessResult runProcess(const std::vector<std::string> &argv);

void writeNew(const std::string &path, std::string_view bytes, mode_t mode = 0644);
void cloneFile(const std::string &from, const std::string &to);

// Files of one operation below hao_out(). A file is written under a private name; publish() gives every file its
// name at once and tells the app size and sha256. Unless accept() ran, the destructor removes all of them.
class Outputs {
  struct Row {
    std::string name, scratch, sha256;
    uint64_t size;
  };
  std::vector<Row> rows;
  std::vector<std::string> published, folders;
  std::mutex lock; // streams of several threads add rows
  std::string customRoot;
  bool accepted = false;
  std::string baseDir() const;

public:
  explicit Outputs(std::string root = {}) : customRoot(std::move(root)) {}
  ~Outputs();
  std::string root() const { return baseDir(); }
  void keep() { accepted = true; }
  // NAME may contain folders ("source-metadata/objc-baseline.json"); they are made on publish.
  void add(const std::string &name, std::string_view bytes);
  // A file written in pieces: write() any number of times, then close(). Nothing is held in memory.
  class Stream {
    Outputs &owner;
    std::string name;
    int fd;
    cache::Sha256 hash;
    uint64_t size = 0;
    size_t row;

  public:
    Stream(Outputs &owner, const std::string &name);
    ~Stream();
    Stream(const Stream &) = delete;
    void write(std::string_view bytes);
    void close();
  };
  // A file the operation wrote itself at hao_out()/NAME (a cache file); it is removed with the others on failure.
  void adopt(const std::string &name, uint64_t size, const std::string &sha256);
  void publish();
  // (publish lists the files in the result by name, whatever order they were added in.)
  // Sends the result and keeps the files. Returns the exit code.
  int accept();
};

// Says in the log how long a named step took, when it goes out of scope: {"log":"step verify-sources 1.84 s"}.
class Step {
  const char *name;
  uint64_t started;

public:
  explicit Step(const char *name);
  ~Step();
};

// Runs BODY and turns what it throws into the worker's stop: a refusal or intake stop becomes "input-differs"
// ("stopped" becomes the stop "stopped"), a missing path "input-differs" ("source-path"), a failed write
// "cannot-write" or "no-space", anything else "worker-failed". Returns the exit code.
int guarded(const std::function<int()> &body);

} // namespace worker
