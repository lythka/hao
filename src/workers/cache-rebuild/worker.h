// What every operation of the worker needs from its surroundings: turning a refusal into the worker's stop, and
// publishing result files so that nothing appears in the output folder before it is complete.
#pragma once
#include "core/check.h"
#include <functional>
#include <string>
#include <vector>

namespace worker {

// Throws cache::Refusal("stopped") once the app has closed standard input.
void running();

// Files of one operation below hao_out(). A file is written under a private name; publish() gives every file its
// name at once and tells the app size and sha256. Unless accept() ran, the destructor removes all of them.
class Outputs {
  struct Row {
    std::string name, scratch, sha256;
    uint64_t size;
  };
  std::vector<Row> rows;
  std::vector<std::string> published, folders;
  bool accepted = false;

public:
  ~Outputs();
  // NAME may contain folders ("source-metadata/objc-baseline.json"); they are made on publish.
  void add(const std::string &name, std::string_view bytes);
  // A file the operation wrote itself at hao_out()/NAME (a cache file); it is removed with the others on failure.
  void adopt(const std::string &name, uint64_t size, const std::string &sha256);
  void publish();
  // Sends the result and keeps the files. Returns the exit code.
  int accept();
};

// Runs BODY and turns what it throws into the worker's stop: a refusal becomes "input-differs" with its reason
// and detail ("stopped" becomes the stop "stopped"), a failed write "cannot-write" or "no-space", anything else
// "fault". Returns the exit code.
int guarded(const std::function<int()> &body);

} // namespace worker
