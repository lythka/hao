// tests/guest/strict.sh: Swift values at the boundary.
//   clean: a tuple of Ints and a class reference copied through native tuple witnesses: certified, no report.
//   gate:  an InlineArray beside a class reference copied the same way: the walk has no rule for an
//          InlineArray, so the value is reported as not certified and passed as found (it equals native).
final class C: @unchecked Sendable { let n: Int; init(_ n: Int) { self.n = n } }

@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func copied<T>(_ v: T) -> T { let w = v; return w }

@main struct Main {
    static func main() {
        switch CommandLine.arguments.dropFirst().first ?? "clean" {
        case "gate":
            let w = copied((InlineArray<2, C>(repeating: C(7)), C(5)))
            print("gate", w.0[1].n, w.1.n)
        default:
            let w = copied((1, C(5), 3))
            print("clean", w.0, w.1.n, w.2)
        }
    }
}
