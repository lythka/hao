// Generated walk-table rows of generic or incomplete provenance in a process that loads only some of the
// table's libraries (tests/guest/svrowimage.sh): this program loads Foundation and Synchronization, no
// SwiftUI and no SwiftData. "stream" boxes a Mutex<AsyncStream<@Sendable () -> ()>.Continuation>
// (noncopyable: only a SAME row admits it) as tests/guest/svnoncopy.swift does; "keys" copies standard and
// Foundation values beside a guest C?? nil through unspecialized generic code, so the walk looks their
// types up: String, [String: String], Data, AnyHashable, and NSObject (its class lies in libobjc, which the
// table does not list).
import Foundation
import Synchronization

@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func counter<T: Sendable>(_ v: T, _ step: @escaping (inout T) -> Void) -> () -> T {
    let m = Mutex(v)
    return { m.withLock { step(&$0); return $0 } }
}
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func copied<X>(_ v: X) -> X { let w = v; return w }
final class C { let n: Int; init(_ n: Int) { self.n = n } }

@main struct Main {
    static func main() {
        setbuf(stdout, nil)
        if CommandLine.arguments.dropFirst().first == "stream" {
            let (stream, c) = AsyncStream<@Sendable () -> ()>.makeStream()
            let f = counter(c) { _ in }
            let sent = f().yield({ })
            f().finish()
            print("stream", sent, f().yield({ })); _ = stream
            return
        }
        let none = Optional<Optional<C>>.none
        let s = copied(("text", none))
        print("string", s.0, s.1 == nil, copied(Optional("x")) ?? "-")
        let d = copied((["a": "b"], none))
        print("dict", d.0, d.1 == nil, copied(Optional<[String: String]>.none) == nil)
        let data = copied((Data([1, 2, 3]), none))
        print("data", Array(data.0), data.1 == nil)
        let h = copied((AnyHashable(5), none))
        print("anyhashable", h.0, h.1 == nil)
        let o = copied((NSObject(), none))
        print("nsobject", o.0.isEqual(o.0), o.1 == nil)
    }
}
