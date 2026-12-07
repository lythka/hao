// Target test (tests/target/README.md): a translated program whose generic
// types over its own types have records in the booted cache's guest region.
// Threads ask for the metadata from launch on; types become ready at
// different times relative to the later admission passes (about 2, 6, 15 and
// 40 s after launch admission, provider version 2) or are decided at their
// first request (version 3). Every pointer any thread got for a key must
// equal every other: one canonical object per key.
//
//   swmd_identity capture   touch every type, then wait (the observer snapshot)
//   swmd_identity run       the identity run against later passes, about 50 s
//   swmd_identity first     the identity run against first requests, about 4 s: each
//                           key asked by 8 threads at once right after its argument
//                           became ready (HAO_VERBOSE=1 prints the hook's decisions)
import Foundation

public struct Fixed { public var a: Int; public var s: String }          // fixed: admissible at launch
public struct LateA { public var url: URL; public var n: Int }            // singleton, ready at 1 s, asked at 9 s
public final class LateC { public var url: URL; public init(_ u: URL) { url = u } }   // singleton class, same
public struct LateR { public var url: URL; public var n: Int }            // ready at 1.9 s, asked from then on
public struct LateN { public var url: URL; public var n: Int }            // ready only after the last pass
public struct Box<T> { public var v: T; public var k: Int }

@inline(never) func box<T>(_ t: T.Type) -> UInt { unsafeBitCast(Box<T>.self, to: UInt.self) }
@inline(never) func touch<T>(_ t: T.Type) -> UInt { unsafeBitCast(t, to: UInt.self) }

final class Seen: @unchecked Sendable {
    let lock = NSLock()
    var answers: [String: Set<UInt>] = [:]
    func note(_ key: String, _ p: UInt) { lock.lock(); answers[key, default: []].insert(p); lock.unlock() }
}
let seen = Seen()
let start = Date()
func at(_ seconds: Double) { let d = seconds - Date().timeIntervalSince(start); if d > 0 { Thread.sleep(forTimeInterval: d) } }
// A start line: every thread is running and waiting before any asks, so the
// first requests of a key overlap instead of following thread creation.
final class StartLine: @unchecked Sendable {
    let cond = NSCondition()
    var arrived = 0, open = false
    func pass() { cond.lock(); arrived += 1; cond.broadcast(); while !open { cond.wait() }; cond.unlock() }
    func release(after n: Int) {
        cond.lock(); while arrived < n { cond.wait() }; open = true; cond.broadcast(); cond.unlock()
    }
}
func ask(_ key: String, threads: Int, rounds: Int, _ get: @escaping @Sendable () -> UInt) {
    let group = DispatchGroup(), line = StartLine()
    for _ in 0..<threads {
        group.enter()
        Thread { line.pass(); for _ in 0..<rounds { seen.note(key, get()) }; group.leave() }.start()
    }
    line.release(after: threads)
    group.wait()
}
let u = URL(string: "https://example.com/x")!

if CommandLine.arguments.dropFirst().first == "capture" {
    for f: () -> UInt in [{ box(Fixed.self) }, { touch(LateA.self) }, { box(LateA.self) }, { touch(LateC.self) },
                          { box(LateC.self) }, { touch(LateR.self) }, { box(LateR.self) }, { touch(LateN.self) },
                          { box(LateN.self) }] { _ = f() }
    print("capture: every type touched; waiting for the snapshot")
    Thread.sleep(forTimeInterval: 600)
    exit(0)
}

if CommandLine.arguments.dropFirst().first == "first" {
    // From launch: Box<Fixed> from 8 threads at once (its first request decides it).
    ask("Box<Fixed>", threads: 8, rounds: 200) { box(Fixed.self) }
    // Each singleton type becomes ready and its Box is asked at once by 8 threads.
    at(1.0); _ = touch(LateA.self); ask("Box<LateA>", threads: 8, rounds: 200) { box(LateA.self) }
    _ = touch(LateC.self); _ = LateC(u); ask("Box<LateC>", threads: 8, rounds: 200) { box(LateC.self) }
    at(1.9); _ = touch(LateR.self); ask("Box<LateR>", threads: 8, rounds: 200) { box(LateR.self) }
    at(3.0); _ = touch(LateN.self); ask("Box<LateN>", threads: 8, rounds: 200) { box(LateN.self) }
} else {
// From launch: Box<Fixed>, from 8 threads (its record is admitted at launch).
ask("Box<Fixed>", threads: 8, rounds: 200) { box(Fixed.self) }
// 1 s: LateA and LateC become ready (first access); Box<LateA>/Box<LateC> not asked yet.
at(1.0); _ = touch(LateA.self); _ = touch(LateC.self); _ = LateC(u)
// 1.9 s: LateR ready and asked from then on by 8 threads, racing the first pass.
at(1.9); _ = touch(LateR.self)
let racing = Thread { while Date().timeIntervalSince(start) < 12 { ask("Box<LateR>", threads: 8, rounds: 50) { box(LateR.self) } } }
racing.start()
// 9 s: after the 2 s and 6 s passes, Box<LateA> and Box<LateC> from 8 threads.
at(9.0)
ask("Box<LateA>", threads: 8, rounds: 200) { box(LateA.self) }
ask("Box<LateC>", threads: 8, rounds: 200) { box(LateC.self) }
// 45 s: after the last pass, LateN becomes ready and Box<LateN> is asked.
at(45.0); _ = touch(LateN.self)
ask("Box<LateN>", threads: 8, rounds: 200) { box(LateN.self) }
}
// Values work through whatever metadata answered. (Inside a function: a
// top-level value of a non-fixed-size type has its metadata built at launch.)
@inline(never) func values() -> String {
    let v = (Box(v: Fixed(a: 1, s: "one"), k: 2), Box(v: LateA(url: u, n: 3), k: 4), Box(v: LateC(u), k: 5))
    return "values: \(v.0.v.s) \(v.0.k) \(v.1.v.url.lastPathComponent) \(v.1.v.n) \(v.2.v.url.host ?? "") \(v.2.k)"
}
print(values())
var ok = true
for key in ["Box<Fixed>", "Box<LateA>", "Box<LateC>", "Box<LateR>", "Box<LateN>"] {
    let s = seen.answers[key] ?? []
    print("\(key): \(s.count) distinct answer(s) \(s.map { String($0, radix: 16) }.sorted())")
    if s.count != 1 { ok = false }
}
print(ok ? "identity: one object per key" : "identity: FAILED")
exit(ok ? 0 : 1)
