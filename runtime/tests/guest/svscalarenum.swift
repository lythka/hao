// A native single-payload enum of integers only (tests/guest/svscalarenum.sh): the standard library's
// ClosedRange<Int>.Index (inRange(Int) or pastEnd: an Int and a trailing tag byte, no extra inhabitant),
// instantiated by the native runtime. Generic code the optimizer does not specialize copies tuples through
// libswiftCore's native tuple witnesses; each tuple holds a `C??` whose outer nil guest code writes as
// arm64's 1 (x86_64's is 2) beside the index, so the walk must certify both parts.
import Darwin

final class C { let n: Int; init(_ n: Int) { self.n = n } }

@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func copied<X>(_ v: X) -> X { let w = v; return w }

func shownC(_ v: C??) -> String {
    switch v { case .none: return "nil"; case .some(.none): return "some(nil)"; case .some(.some(let c)): return "some(\(c.n))" }
}

@main struct Main {
    static func main() {
        setbuf(stdout, nil)
        let r = 0...5
        let cs: [C??] = [.none, .some(nil), .some(.some(C(3)))]
        for c in cs {
            for i in [r.startIndex, r.index(after: r.startIndex), r.endIndex] {
                let t = copied((c, i))
                print("index", shownC(t.0), t.1 == r.endIndex ? "end" : "\(r[t.1])")
            }
        }
        print("indices", copied(Array(r.indices)).count, copied(Optional(r.endIndex)) == r.endIndex)
    }
}
