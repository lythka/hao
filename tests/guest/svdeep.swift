// Large and deeply nested Swift values at guest calls of native value witnesses (tests/guest/svdeep.sh).
// Generic code the optimizer does not specialize copies each value through libswiftCore's native tuple
// witnesses. Each holds `C??` nils whose outer nil guest code writes as arm64's encoding (x86_64's differs), and
// guest structs (`G`: their own guest witnesses) beside them. The tuple types are built at run time by generic
// recursion, so their metadata is the runtime's.
//   deep N:  a tuple nested N deep, ((((C??, G), G), G) ...), each level beside a guest struct.
//   bare N:  a tuple nested N deep, ((((C??, Int), Int), Int) ...), with no guest struct; first a live C?? (no
//            nil to convert), then the nils.
//   wide:    one tuple of a C?? and 40 guest structs.
//   big:     a C?? beside a guest struct of 4104 bytes.
//   chain N: a tuple nested N deep whose levels alternate C?? nils and guest structs, copied at every depth on
//            the way down (each prefix type is analysed once).
//   time N:  the 40-deep tuple copied N times (the per-call cost).
import Foundation

final class C { let n: Int; init(_ n: Int) { self.n = n } }
struct G { var n: Int; var c: C? }
typealias I8 = (Int, Int, Int, Int, Int, Int, Int, Int)
typealias I64 = (I8, I8, I8, I8, I8, I8, I8, I8)
struct Big { var a: (I64, I64, I64, I64, I64, I64, I64, I64); var b: C? }

@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func copied<T>(_ v: T) -> T { let w = v; return w }

func shown(_ v: C??) -> String {
    switch v { case .none: return "nil"; case .some(.none): return "some(nil)"; case .some(.some(let c)): return "\(c.n)" }
}
@inline(never) func nilAt(_ i: Int) -> C?? { i % 3 == 0 ? .none : i % 3 == 1 ? .some(nil) : .some(.some(C(i))) }

// Nest V in N levels of (V, G); at the bottom copy it and show every part.
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func deep<T>(_ v: T, _ n: Int, _ show: @escaping (T) -> String) -> String {
    if n == 0 { return show(copied(v)) }
    return deep((v, G(n: n, c: n % 2 == 0 ? C(-n) : nil)), n - 1,
                { t in show(t.0) + " " + String(t.1.n) + (t.1.c == nil ? "" : "c") })
}
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func bare<T>(_ v: T, _ n: Int, _ show: @escaping (T) -> String) -> String {
    if n == 0 { return show(copied(v)) }
    return bare((v, n), n - 1, { t in show(t.0) + " " + String(t.1) })
}
// Every present Optional selects a tuple payload with another Optional below it.
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func optional<T>(_ v: T, _ n: Int, _ show: @escaping (T) -> String) -> String {
    if n == 0 { return show(copied(v)) }
    return optional(Optional.some((C(n), v, n)), n - 1, { t in
        guard let t else { return "none" }
        return show(t.1) + " " + String(t.2) + "c" + String(t.0.n)
    })
}
// Known gap: the enclosing Optional consumes a third pointer inhabitant.
// The current selected path supports only two. Report-only execution forwards
// the inner arm64 nil to a native tuple witness, which then tries to retain 1.
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func optionalXI<T>(_ v: T, _ show: @escaping (T) -> String) -> String {
    let wrapped = Optional.some((v, 1))
    guard let result = copied(wrapped) else { return "none" }
    return show(result.0) + " " + String(result.1)
}
// Alternate a C?? and a G at each level, copying every prefix on the way down.
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func chain<T>(_ v: T, _ n: Int, _ show: @escaping (T) -> String) -> String {
    let here = show(copied(v))
    if n == 0 { return here }
    let next = chain((v, nilAt(n), G(n: n, c: nil)), n - 1, { t in show(t.0) + " " + shown(t.1) + " " + String(t.2.n) })
    return n % 8 == 0 ? here + "\n" + next : next
}
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func timed<T>(_ v: T, _ n: Int, _ count: Int, _ show: @escaping (T) -> String) -> String {
    if n == 0 {
        var w = v
        let start = DispatchTime.now().uptimeNanoseconds
        for _ in 0..<count { w = copied(w) }
        let ns = DispatchTime.now().uptimeNanoseconds - start
        FileHandle.standardError.write("svdeep time: \(count) copies \(ns / 1000) us\n".data(using: .utf8)!)
        return show(w)
    }
    return timed((v, G(n: n, c: nil)), n - 1, count, { t in show(t.0) + " " + String(t.1.n) })
}

@main struct Main {
    static func main() {
        setbuf(stdout, nil)
        let args = CommandLine.arguments.dropFirst()
        let n = args.dropFirst().first.flatMap { Int($0) } ?? 40
        switch args.first ?? "deep" {
        case "deep":
            for i in 0..<3 { print("deep", n, deep(nilAt(i), n, shown)) }
        case "bare":
            for i in [2, 0, 1] { print("bare", n, bare(nilAt(i), n, shown)) }
        case "optional-xi":
            for i in 0..<3 { print("optional-xi", optionalXI(nilAt(i), shown)) }
        case "optional":
            for i in 0..<3 { print("optional", n, optional(nilAt(i), n, shown)) }
        case "wide":
            for i in 0..<3 {
                let g = G(n: 1, c: nil)
                let w = copied((nilAt(i), g, g, g, g, g, g, g, g, g, g, g, g, g, g, g, g, g, g, g, g,
                                g, g, g, g, g, g, g, g, g, g, g, g, g, g, g, g, g, g, g, G(n: 40, c: C(4))))
                print("wide", shown(w.0), w.1.n, w.40.n, w.40.c!.n)
            }
        case "big":
            for i in 0..<3 {
                var b = Big(a: (zero(), zero(), zero(), zero(), zero(), zero(), zero(), zero()), b: C(9))
                b.a.7.7.7 = i
                let w = copied((nilAt(i), b))
                print("big", shown(w.0), w.1.a.7.7.7, w.1.b!.n, MemoryLayout<(C??, Big)>.size)
            }
        case "chain":
            print("chain", n, chain(nilAt(0), n, shown))
        case "time":
            print("time", timed(nilAt(0), n, args.dropFirst(2).first.flatMap { Int($0) } ?? 10000, shown).count)
        default:
            print("unknown part"); exit(2)
        }
    }
}
@inline(never) func zero() -> I64 { let z: I8 = (0, 0, 0, 0, 0, 0, 0, 0); return (z, z, z, z, z, z, z, z) }
