// swift_dynamicCast from guest code (src/bridge/swift/swiftvalue.c hao_swift_dyncast_*): an unspecialized `x as? T` reads
// its source with the native witnesses and writes the destination in the native encoding. With String??, C??
// and Int?? (String??'s outer nil is word 1 on arm64, 2 on x86_64), boxed in Any or cast from NSString and
// NSNull, the guest's nils were read as other values and the native ones written back: a crash at the first
// cast. Every line must equal native arm64.
import Foundation

final class C: CustomStringConvertible { let n: Int; init(_ n: Int) { self.n = n }; var description: String { "C\(n)" } }
@inline(never) func cast<T>(_ a: Any, to: T.Type) -> T? { a as? T }
@inline(never) func castOpt<T>(_ a: Any, to: T.Type) -> String { cast(a, to: T.self).map { "some(\(String(describing: $0)))" } ?? "nil" }
@inline(never) func box<T>(_ t: T) -> Any { t }
/* read inline: a guest switch over the cast's result */
@inline(never) func kind(_ v: String??) -> String {
    switch v { case .none: return "nil"; case .some(.none): return "some(nil)"; case .some(.some(let s)): return "some(\(s))" }
}

/* one value at a time: at -Onone an array of them would be read by native generic code out of storage guest
 * code wrote (docs/ISSUES.md, not covered) */
@inline(never) func strings(_ k: Int, _ v: String??) {
    print("String??", k, castOpt(box(v), to: String??.self), castOpt(box(v), to: String?.self), castOpt(box(v), to: String.self))
    print("String?? inline", k, kind(cast(box(v), to: String??.self) ?? nil), kind(cast(box(v), to: String?.self)))
}
@inline(never) func objects(_ k: Int, _ v: C??) { print("C??", k, castOpt(box(v), to: C??.self), castOpt(box(v), to: C?.self)) }

#if !LATE_LOAD
@main
#endif
struct Main {
    static func main() {
        strings(0, nil)
        strings(1, .some(nil))
        strings(2, "x")
        objects(0, nil)
        objects(1, .some(nil))
        objects(2, .some(C(1)))
        print("NSString", castOpt("macos" as NSString, to: String?.self), castOpt("macos" as NSString, to: String??.self),
              kind(cast("macos" as NSString, to: String?.self)))
        print("NSNull", castOpt(NSNull(), to: String?.self), castOpt(NSNull(), to: String??.self))
        print("Int", castOpt(5, to: Int??.self), castOpt(Optional<Int>.none as Any, to: Int??.self))
    }
}

#if LATE_LOAD
@_cdecl("run_casts") public func runCasts() { Main.main() }
#endif
