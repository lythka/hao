// A native library of generic module-level functions (tests/perf/run.sh genbench): its x86_64 slice runs
// natively under hao (HAO_NATIVE_APP_LIBS=1), so a guest call with T = C?? converts the result.
@inline(never) public func same<T>(_ t: T) -> T { t }
@inline(never) public func emptyOne<T>(_: T.Type) -> T? { nil }
