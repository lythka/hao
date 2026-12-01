// A multi-payload enum with an indirect case and a trailing tag byte (tests/guest/svindirect.sh): payloads an
// indirect (String, String) (its box pointer inline), an Int (no spare bits, so the tag is a byte after the
// 8-byte payload area) and a class reference, and two empty cases: size 9, 0xfc extra inhabitants on both
// architectures. Built with layout-string value witnesses, so native witnesses copy it. Generic code the
// optimizer does not specialize copies tuples beside a `C??` (arm64's outer nil 1, x86_64's 2) and Arrays.
import Darwin

final class C { let n: Int; init(_ n: Int) { self.n = n } }
enum M { indirect case a(String, String); case b(Int); case c(C); case x, y }

@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func copied<X>(_ v: X) -> X { let w = v; return w }

func shownC(_ v: C??) -> String {
    switch v { case .none: return "nil"; case .some(.none): return "some(nil)"; case .some(.some(let c)): return "some(\(c.n))" }
}
func shown(_ m: M) -> String {
    switch m { case .a(let s, let t): return "a(\(s) \(t))"; case .b(let n): return "b(\(n))"; case .c(let c): return "c(\(c.n))"
    case .x: return "x"; case .y: return "y" }
}

@main struct Main {
    static func main() {
        setbuf(stdout, nil)
        let ms: [M] = [.a("p", "q"), .b(4), .c(C(5)), .x, .y]
        let cs: [C??] = [.none, .some(nil), .some(.some(C(3)))]
        for c in cs { for m in ms { let t = copied((c, m)); print("pair", shownC(t.0), shown(t.1)) } }
        print("array", copied(ms).map(shown), copied(Optional(M.y)).map(shown) ?? "nil")
    }
}
