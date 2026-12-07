// Target test (tests/target/README.md): controlled interleavings of one
// generic metadata key's allocating owner, the later admission pass that
// publishes the key's record, and translated and native requesters.
//
// swmd_hold.dylib (x86_64, inserted into the hao process) holds the owner
// before its provider lookup or after a miss and releases it when the pass
// asks for the same key, after publishing. Each case's key is Box<T> over its
// own singleton type, made ready shortly before one pass (about 2, 6, 15 and
// 40 s after launch admission):
//   A  translated owner held before the provider lookup  -> the record is adopted
//   B  translated owner held after a miss                 -> the owner's object stays
//   C  native owner held before the provider lookup       -> the record is adopted
//   D  native owner held after a miss                     -> the owner's object stays
// In every case translated and native threads are started while the owner is
// held; every pointer (owner, waiters, the pass) is kept and must be one
// object. Proven: the owner/pass order and that every answer is one object.
// Not proven: that each waiter entered Swift's wait before the release.
//
//   swmd_interleave capture          touch every type, then wait (the observer snapshot)
//   swmd_interleave run  HELPER      the target run, about 45 s
//   swmd_interleave host HELPER      host self-test: no provider; the helper asks
//                                    from a queue with the pass's label instead
import Foundation

public struct HoldA { public var url: URL; public var n: Int }
public struct HoldB { public var url: URL; public var n: Int }
public struct HoldC { public var url: URL; public var n: Int }
public struct HoldD { public var url: URL; public var n: Int }
public struct Box<T> { public var v: T; public var k: Int }

@inline(never) func box<T>(_ t: T.Type) -> UInt { unsafeBitCast(Box<T>.self, to: UInt.self) }
@inline(never) func touch<T>(_ t: T.Type) -> UInt { unsafeBitCast(t, to: UInt.self) }

let mode = CommandLine.arguments.dropFirst().first ?? ""
if mode == "capture" {
    for f: () -> UInt in [{ touch(HoldA.self) }, { box(HoldA.self) }, { touch(HoldB.self) }, { box(HoldB.self) },
                          { touch(HoldC.self) }, { box(HoldC.self) }, { touch(HoldD.self) }, { box(HoldD.self) }] { _ = f() }
    print("capture: every type touched; waiting for the snapshot")
    Thread.sleep(forTimeInterval: 600)
    exit(0)
}
guard (mode == "run" || mode == "host") && CommandLine.arguments.count == 3 else {
    print("usage: swmd_interleave capture | run HELPER | host HELPER"); exit(2)
}
let target = mode == "run"
guard let lib = dlopen(CommandLine.arguments[2], RTLD_NOW) else { print("helper: \(String(cString: dlerror()))"); exit(2) }
func fn<F>(_ name: String, _ type: F.Type) -> F { unsafeBitCast(dlsym(lib, name)!, to: type) }
let active = fn("swmd_hold_active", (@convention(c) () -> UInt).self)
let arm = fn("swmd_hold_arm", (@convention(c) (UInt, UInt, UInt, UInt) -> UInt).self)
let waitHeld = fn("swmd_hold_wait", (@convention(c) (UInt) -> UInt).self)
let native = fn("swmd_hold_native", (@convention(c) (UInt, UInt, UInt, UInt) -> UInt).self)
let join = fn("swmd_hold_join", (@convention(c) (UInt, UInt) -> UInt).self)
let report = fn("swmd_hold_report", (@convention(c) (UInt) -> UInt).self)
let fakePass = fn("swmd_hold_fake_pass", (@convention(c) (UInt) -> UInt).self)
guard active() == 1 else { print("helper: not inserted (DYLD_INSERT_LIBRARIES)"); exit(2) }

// Box's type descriptor, from another key's metadata (word 1 of value metadata).
let descriptor = UnsafePointer<UInt>(bitPattern: unsafeBitCast(Box<Int>.self, to: UInt.self))![1] & 0x7fff_ffff_ffff
let start = Date()
func at(_ seconds: Double) { let d = seconds - Date().timeIntervalSince(start); if d > 0 { Thread.sleep(forTimeInterval: d) } }
final class Answers: @unchecked Sendable {
    let lock = NSLock()
    var set = Set<UInt>()
    func note(_ p: UInt) { lock.lock(); set.insert(p); lock.unlock() }
}

var ok = true
func check(_ c: Bool, _ what: String) { if !c { print("  FAILED: \(what)"); ok = false } }
// The helper refuses to arm while the previous case's pass is still running: stop.
func armOrStop(_ descriptor: UInt, _ argument: UInt, _ hold: UInt, _ thisThread: UInt) {
    if arm(descriptor, argument, hold, thisThread) == 0 {
        print("  FAILED: the previous case's pass did not finish; stopping"); exit(1)
    }
}

func runCase<T>(_ name: String, _ t: T.Type, nativeOwner: Bool, where hold: UInt, ready: Double, armAt: Double) {
    at(ready); let argument = touch(t)                       // ready: singleton initialized
    at(armAt)
    let translated = Answers(), owner = Answers()
    let group = DispatchGroup()
    func guestThread(_ body: @escaping @Sendable () -> Void) {
        group.enter(); Thread { body(); group.leave() }.start()
    }
    var held: UInt = 0
    if nativeOwner {
        armOrStop(descriptor, argument, hold, 0)
        // The first native thread asks alone and is held; four more ask while it is.
        held = native(5, 50, 1, 5000) == 5 ? waitHeld(0) : 0
    } else {
        armOrStop(descriptor, argument, hold, 0)
        guestThread { armOrStop(descriptor, argument, hold, 1); owner.note(box(T.self)) }
        held = waitHeld(5000)
        if held != 0 { _ = native(4, 50, 0, 0) }
    }
    check(held == hold, "\(name): owner held at \(hold) (got \(held))")
    if held != 0 {
        for _ in 0..<6 { guestThread { for _ in 0..<50 { translated.note(box(T.self)) } } }
        if !target { _ = fakePass(300) }
    }
    group.wait()
    var nativeAnswers = [UInt](repeating: 0, count: 64)
    let n = nativeAnswers.withUnsafeMutableBufferPointer { join(UInt(bitPattern: $0.baseAddress!), 64) }
    var r = [UInt](repeating: 0, count: 8)
    _ = r.withUnsafeMutableBufferPointer { report(UInt(bitPattern: $0.baseAddress!)) }
    let (released, passAsked, passAnswer, allocations, allocated, ownerNative) = (r[1], r[2], r[3], r[4], r[5], r[6])
    let all = translated.set.union(owner.set).union(nativeAnswers.prefix(Int(n))).union([passAnswer])
    let canonical = all.first ?? 0
    let adopted = target && hold == 1
    print("\(name) (\(nativeOwner ? "native" : "translated") owner held \(hold == 1 ? "before its provider lookup" : "after a miss")): "
          + "released by \(released == 1 ? "the pass's request" : released == 2 ? "TIMEOUT" : "nothing"), "
          + "pass asked while held \(passAsked == 1); translated \(translated.set.union(owner.set).count) distinct, "
          + "native \(n) distinct, pass \(passAnswer == canonical ? "same" : "DIFFERENT"); "
          + "allocations \(allocations), canonical \(allocations > 0 && allocated == canonical ? "the owner's object" : "not allocated here (prebuilt)")")
    check(ownerNative == (nativeOwner ? 1 : 0), "\(name): the held owner is \(nativeOwner ? "native" : "translated")")
    check(released == 1 && passAsked == 1, "\(name): the pass asked for the key while the owner was held")
    check(all.count == 1 && canonical != 0, "\(name): one object (\(all.map { String($0, radix: 16) }.sorted()))")
    check(n >= 1 && translated.set.count == 1, "\(name): native and translated waiters answered")
    if adopted { check(allocations == 0, "\(name): the published record was adopted (no allocation)") }
    else { check(allocations == 1 && allocated == canonical, "\(name): the owner's own object is canonical") }
}

runCase("A", HoldA.self, nativeOwner: false, where: 1, ready: target ? 0.6 : 0.1, armAt: target ? 1.0 : 0.2)
runCase("B", HoldB.self, nativeOwner: false, where: 2, ready: target ? 4.0 : 0.3, armAt: target ? 4.5 : 0.4)
runCase("C", HoldC.self, nativeOwner: true, where: 1, ready: target ? 13.0 : 0.5, armAt: target ? 13.5 : 0.6)
runCase("D", HoldD.self, nativeOwner: true, where: 2, ready: target ? 37.5 : 0.7, armAt: target ? 38.0 : 0.8)
// Values work through whatever metadata answered (inside a function: see swmd_identity).
@inline(never) func values() -> String {
    let u = URL(string: "https://example.com/x")!
    let v = (Box(v: HoldA(url: u, n: 1), k: 2), Box(v: HoldB(url: u, n: 3), k: 4),
             Box(v: HoldC(url: u, n: 5), k: 6), Box(v: HoldD(url: u, n: 7), k: 8))
    return "values: \(v.0.v.n) \(v.0.k) \(v.1.v.n) \(v.1.k) \(v.2.v.url.lastPathComponent) \(v.2.k) \(v.3.v.n) \(v.3.k)"
}
print(values())
print(ok ? "interleave: one object per key in every order" : "interleave: FAILED")
exit(ok ? 0 : 1)
