// A first Optional over a native struct whose extra inhabitants are a pointer word's, as the result of a
// native generic function (AsyncIteratorProtocol.next(), called from generic code the optimizer does not
// specialize) (tests/guest/svnativeopt.sh). The struct is Network's NWPath: resilient, its module has no
// frozen struct (the frozen-struct table does not cover it), and it holds enums, so the walk checks the
// value native code made: its nil is the word 0 on both architectures.
//   empty: a finished stream's nil;  path: NWPathMonitor's first path (present).
import Darwin
import Network
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func next<S: AsyncSequence>(_ s: S) async throws -> S.Element? { var it = s.makeAsyncIterator(); return try await it.next() }
@main struct Main { static func main() async throws {
    setbuf(stdout, nil)
    let empty = AsyncStream<NWPath> { $0.finish() }
    print("empty", try await next(empty) == nil)
    let monitor = NWPathMonitor()
    print("path", try await next(monitor) != nil)
    monitor.cancel()
}}
