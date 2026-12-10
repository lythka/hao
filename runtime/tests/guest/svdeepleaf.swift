// Values whose scalar leaves lie past the value walk's depth bound (tests/guest/svdeepleaf.sh): a `C??` beside
// 15 nested `(Int, X?)` levels ending in `(Int, (Int, UInt8))`, so the last Int and the UInt8 are at depth 33,
// copied through libswiftCore's native tuple witnesses by generic code the optimizer does not specialize. The `C??` outer nil (arm64's 1, x86_64's 2)
// must be converted, so the whole value must be certified, its deepest leaves included.
import Darwin

final class C { let n: Int; init(_ n: Int) { self.n = n } }
typealias Deep = (Int, (Int, (Int, (Int, (Int, (Int, (Int, (Int, (Int, (Int, (Int, (Int, (Int, (Int, (Int, (Int, (Int, UInt8))?)?)?)?)?)?)?)?)?)?)?)?)?)?)?)

@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func copied<X>(_ v: X) -> X { let w = v; return w }

func shownC(_ v: C??) -> String {
    switch v { case .none: return "nil"; case .some(.none): return "some(nil)"; case .some(.some(let c)): return "some(\(c.n))" }
}
func leaf(_ d: Deep) -> String { String(describing: d).filter { $0.isNumber || $0 == "," } }

@main struct Main {
    static func main() {
        setbuf(stdout, nil)
        let d: Deep = (14, (13, (12, (11, (10, (9, (8, (7, (6, (5, (4, (3, (2, (1, (0, (98, (99, UInt8(7))))))))))))))))))
        let cs: [C??] = [.none, .some(nil), .some(.some(C(3)))]
        for c in cs { let t = copied((c, d)); print(shownC(t.0), leaf(t.1)) }
    }
}
