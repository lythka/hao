// The source baselines: what Apple's cache holds before anything is changed, decoded in full and written as the
// documents under source-metadata/ that the later phases compare against.
#pragma once
#include "../core/family.h"
#include "../core/json.h"
#include "../worker.h"

namespace prepare {
using namespace cache;

// Writes selector/class/protocol-canonical.json, protocol-objects.json, objc-baseline.json, swift-baseline.json,
// cached-loader-baseline.json, program-baselines/NNNN.json and program-inventory.json through OUTPUTS, each
// below "source-metadata/". NAMED is the folder the documents say they are in. Independent tables are read on
// up to THREADS threads; the documents do not depend on it.
void sourceMetadata(const Family &family, worker::Outputs &outputs, const std::string &named, unsigned threads);

// Runs WORK(i) for i below COUNT on up to THREADS threads; the first failure is thrown after all have ended.
void parallel(size_t count, unsigned threads, const std::function<void(size_t)> &work);

} // namespace prepare
