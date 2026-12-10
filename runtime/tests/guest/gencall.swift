// Guest values lent to native generic functions (src/bridge/swift/swiftcc.c gencall): an unspecialized call of a native
// generic function passes a T argument by address, and the native code reads it with T's native witnesses. With
// T = String??, C?? or Int?? the guest wrote the nils in the arm64 encoding (String??'s outer nil is word 1 on
// arm64 and 2 on x86_64), which the native code read as other values: String(describing:) printed
// Optional(Optional("")) for nil, Hasher.combine hashed a String whose object word is 1 and crashed.
// Shapes (tests/guest/gencall_lib.swift and the standard library): a free function with a where clause, one
// forwarding its argument into its generic result, initializers (String.init(describing:), a resilient struct's),
// a resilient struct's method (self in x20), its mutating method, a static method, a class's method and static
// method, an extension method of String (self in registers after the formal arguments), a frozen struct's
// mutating method (Hasher.combine, where A: Hashable) and a free function with two inout arguments (swap).
// Stage 2 (contexts()): methods of generic types and protocol extensions: Dictionary's subscript, Collection.first
// (Element, inherited from Sequence), a library generic struct's methods and a protocol extension's Self.Item?.
// Built -Onone (every call reaches the unspecialized native entry) and -O; every line must equal native arm64.
// Not covered (docs/ISSUES.md): native generic code reading storage guest code wrote (an array of T at -Onone).
import GCLib

final class C: CustomStringConvertible, Hashable {
    let n: Int
    init(_ n: Int) { self.n = n }
    var description: String { "C\(n)" }
    static func == (a: C, b: C) -> Bool { a.n == b.n }
    func hash(into h: inout Hasher) { h.combine(n) }
}

@inline(never) func shown<T>(_ t: T) -> String { String(describing: t) }
@inline(never) func hashed<T: Hashable>(_ t: T) -> Int { var h = Hasher(); h.combine(t); return h.finalize() }
@inline(never) func swapped<T>(_ a: T, _ b: T) -> (T, T) { var x = a, y = b; swap(&x, &y); return (x, y) }

/* hashes are seeded per process: compare them, do not print them */
@inline(never) func pair<T: Hashable>(_ name: String, _ a: T, _ b: T) {
    print(name, "hash", hashed(a) == hashed(a), hashed(a) == hashed(b), "|", shown(a), shown(b))
    let (x, y) = swapped(a, b)
    print(name, "swap", shown(x), shown(y))
}

/* one value at a time: at -Onone an array of T would be read by the native Array's generic entries, out of
 * storage guest code wrote (not a call's argument) */
@inline(never) func one<T: Hashable>(_ name: String, _ k: Int, _ v: T) {
    print(name, k, shown(v), "|", describeFree(v, k), "|", shown(echo(v, "e", k)))
    var box = Box(v, tag: k)
    print(name, k, box.seen, "|", box.describe(v, 1), "|", box.take(v), "|", Box.describeStatic(v, 2))
    let holder = Holder(tag: k)
    print(name, k, holder.describe(v, 3), "|", Holder.describeStatic(v), "|", "self-in-registers".describeWith(v, 4))
}

/* methods of generic types and protocol extensions, from unspecialized generic code; the results are read
 * inline (a String(describing:) would read them natively, in either encoding) */
@inline(never) func lookup<K: Hashable, V>(_ d: [K: V], _ k: K) -> V? { d[k] }
@inline(never) func firstOf<S: Collection>(_ c: S) -> S.Element? { c.first }
@inline(never) func kindS(_ v: String??) -> String {
    switch v { case .none: return "nil"; case .some(.none): return "some(nil)"; case .some(.some(let s)): return "some(\(s))" }
}
@inline(never) func kindC(_ v: C??) -> String {
    switch v { case .none: return "nil"; case .some(.none): return "some(nil)"; case .some(.some(let c)): return "some(\(c))" }
}
@inline(never) func contexts() {
    let d: [String: String?] = ["a": nil, "b": "B"]
    print("lookup", kindS(lookup(d, "a")), kindS(lookup(d, "b")), kindS(lookup(d, "zz")))
    let dc: [Int: C?] = [1: nil, 2: C(5)]
    print("lookup C", kindC(lookup(dc, 1)), kindC(lookup(dc, 2)), kindC(lookup(dc, 3)))
    print("first", kindS(firstOf([] as [String?])), kindS(firstOf([nil] as [String?])), kindS(firstOf(["q"] as [String?])))
    let g = G<String?>(t: nil), g2 = G<String?>(t: "x")
    print("G", kindS(g.get(1)), kindS(g2.get(2)), kindS(g.m(nil as String?, 3)), kindS(G<Int>.s("s" as String?, 4)))
    print("Holding", kindS(Bag<String?>(item: nil).firstItem()), kindS(Bag<String?>(item: "z").firstItem()))
}

@inline(never) func protocols(_ value: String??) {
    print("protocols", describeEncodable(value), describeDecodable(value), kindS(echoCodable(value)))
}

@main struct Main {
    static func main() {
        one("String??", 0, nil as String??)
        one("String??", 1, .some(nil) as String??)
        one("String??", 2, "x" as String??)
        one("String??", 3, "a-string-longer-than-fifteen-bytes" as String??)
        one("C??", 0, nil as C??)
        one("C??", 1, .some(nil) as C??)
        one("C??", 2, .some(C(7)) as C??)
        one("Int??", 0, nil as Int??)
        one("Int??", 1, .some(nil) as Int??)
        one("Int??", 2, 0 as Int??)
        pair("String??", nil as String??, .some(nil))
        pair("String??", .some(nil) as String??, "x")
        pair("C??", nil as C??, .some(nil))
        pair("C??", .some(nil) as C??, .some(C(7)))
        pair("Int??", nil as Int??, .some(nil))
        pair("Int??", 0 as Int??, nil)
        contexts()
        protocols(nil)
        protocols(.some(nil))
        protocols(.some(.some("value")))
    }
}
