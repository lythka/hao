// Parameter-pack generics for tests/host/swmd_packs.c: records of these
// types are admitted through the runtime's own graph code against the real
// Swift runtime (docs/swift-metadata.md). The compiler allows one type pack
// per generic level and none in enums, so the shapes are: a struct over a pack,
// a pack with a pack conformance (a witness-table pack), a nested generic
// inside a pack context, and a class over a pack (refused: no class records).
import Foundation

public struct Plain: Hashable { public var a: Int; public var s: String; public init(_ a: Int, _ s: String) { self.a = a; self.s = s } }
public struct Plain2: Hashable { public var a: Int; public var s: String; public init(_ a: Int, _ s: String) { self.a = a; self.s = s } }
public struct Wrap: Hashable { public var s: String; public init(_ s: String) { self.s = s } }
public struct Pair<T> { public var first: T; public var count: Int; public init(_ first: T, _ count: Int) { self.first = first; self.count = count } }

public struct Tup<each T> { public var content: (repeat each T); public var tag: Int
    public init(_ c: repeat each T, tag: Int) { content = (repeat each c); self.tag = tag } }
public struct Tup2<each T> { public var content: (repeat each T); public init(_ c: repeat each T) { content = (repeat each c) } }
public struct HPack<each T: Hashable> { public var content: (repeat each T)
    public init(_ c: repeat each T) { content = (repeat each c) }
    public func same(_ o: Self) -> Bool {
        var all = true
        repeat all = all && pkEqual(each content, each o.content)
        return all
    }
    public func hashes(_ o: Self) -> Bool {
        var all = true
        repeat all = all && (each content).hashValue == (each o.content).hashValue
        return all
    }
}
private func pkEqual<V: Hashable>(_ a: V, _ b: V) -> Bool { a == b }
public struct Outer<each T> { public struct Inner<U> { public var u: U; public var t: (repeat each T)
    public init(_ u: U, _ t: repeat each T) { self.u = u; self.t = (repeat each t) } } }
public final class CPack<each T> { public var v: (repeat each T); public init(_ v: repeat each T) { self.v = (repeat each v) } }
// Singleton (in-place) initialization: never a fixed type argument at launch.
public struct LateStruct { public var url: URL; public var n: Int }

private func raw(_ t: Any.Type) -> UnsafeRawPointer { unsafeBitCast(t, to: UnsafeRawPointer.self) }

@_cdecl("pk_plain") public func pkPlain() -> UnsafeRawPointer { raw(Plain.self) }
@_cdecl("pk_pair_plain") public func pkPairPlain() -> UnsafeRawPointer { raw(Pair<Plain>.self) }
@_cdecl("pk_pair_plain2") public func pkPairPlain2() -> UnsafeRawPointer { raw(Pair<Plain2>.self) }
// The records: compiled accessors pass on-stack packs.
@_cdecl("pk_tup") public func pkTup() -> UnsafeRawPointer { raw(Tup<Pair<Plain>, Int>.self) }
@_cdecl("pk_hpack") public func pkHPack() -> UnsafeRawPointer { raw(HPack<Int, String>.self) }
@_cdecl("pk_inner") public func pkInner() -> UnsafeRawPointer { raw(Outer<Plain>.Inner<Plain>.self) }
// Templates of the same layouts (other arguments) and a sibling over the same pack.
@_cdecl("pk_tup_template") public func pkTupTemplate() -> UnsafeRawPointer { raw(Tup<Pair<Plain2>, Int>.self) }
@_cdecl("pk_hpack_template") public func pkHPackTemplate() -> UnsafeRawPointer { raw(HPack<Int, Wrap>.self) }
@_cdecl("pk_inner_template") public func pkInnerTemplate() -> UnsafeRawPointer { raw(Outer<Plain2>.Inner<Plain>.self) }
@_cdecl("pk_tup2") public func pkTup2() -> UnsafeRawPointer { raw(Tup2<Pair<Plain>, Int>.self) }
@_cdecl("pk_cpack") public func pkCPack() -> UnsafeRawPointer { raw(CPack<Plain>.self) }
@_cdecl("pk_late") public func pkLate() -> UnsafeRawPointer { raw(LateStruct.self) }
@_cdecl("pk_tup_late") public func pkTupLate() -> UnsafeRawPointer { raw(Tup<LateStruct>.self) }
@_cdecl("pk_tup_plain_template") public func pkTupPlainTemplate() -> UnsafeRawPointer { raw(Tup<Plain2>.self) }
// The same type through a mangled-name lookup (heap packs).
@_cdecl("pk_tup_by_name") public func pkTupByName() -> UnsafeRawPointer {
    raw(_typeByName(_mangledTypeName(Tup<Pair<Plain>, Int>.self)!)!)
}

// Foundation's Predicate<each Input>: a pack generic whose descriptor is in the
// shared cache (a native descriptor). Records of it test guest-key provenance:
// over a pack of cache types (Int) or the empty pack they have no guest key and
// are refused; over a pack holding a guest type (Plain) they are the guest's.
// Predicate<String> and Predicate<> are the templates (built first).
@_cdecl("pk_pred_string") public func pkPredString() -> UnsafeRawPointer { raw(Predicate<String>.self) }
@_cdecl("pk_pred_empty") public func pkPredEmpty() -> UnsafeRawPointer { raw(Predicate< >.self) }
@_cdecl("pk_pred_int") public func pkPredInt() -> UnsafeRawPointer { raw(Predicate<Int>.self) }
@_cdecl("pk_pred_plain") public func pkPredPlain() -> UnsafeRawPointer { raw(Predicate<Plain>.self) }
@_cdecl("pk_pred_behaviour") public func pkPredBehaviour() {
    let p = #Predicate<Plain> { $0.a > 2 }
    let q = p
    print("predicate: \((try? p.evaluate(Plain(3, "x"))) ?? false) \((try? q.evaluate(Plain(1, "y"))) ?? true) \(String(describing: type(of: p)))")
}

// Behaviour, one line each; compared between a run with admission and one without.
@_cdecl("pk_behaviour") public func pkBehaviour() {
    var t = Tup(Pair(Plain(4, "four"), 2), 9, tag: 7)
    let copy = t
    t.tag += 1
    t.content = (Pair(Plain(5, "five"), 3), 10)
    print("tup: \(t.content) \(t.tag) copy \(copy.content) \(copy.tag) \(MemoryLayout<Tup<Pair<Plain>, Int>>.size) \(String(describing: Tup<Pair<Plain>, Int>.self))")
    let any: Any = t
    print("cast: \((any as? Tup<Pair<Plain>, Int>) != nil) \((any as? Tup<Pair<Plain2>, Int>) == nil) \(Mirror(reflecting: t).children.map { $0.label ?? "-" })")
    let h = HPack(3, "x"), g = HPack(3, "x"), k = HPack(3, "y")
    print("hpack: \(h.same(g)) \(h.same(k)) \(h.hashes(g)) \(MemoryLayout<HPack<Int, String>>.stride) \(String(describing: type(of: h)))")
    let i = Outer<Plain>.Inner(Plain(1, "u"), Plain(2, "t"))
    print("inner: \(i.u.a) \(i.t) \(String(describing: type(of: i)))")
    let c = CPack(Plain(5, "c"))
    print("class: \(c.v) \(String(describing: type(of: c)))")
}

/// Conditional conformances whose witness tables hold a witness-table pack, and a plain witness beside one.
public protocol Marked { static var mark: Int { get } }
extension Tup: Marked where repeat each T: Hashable { public static var mark: Int { 1 } }
public struct Mixed<A, each T> { public var a: A?; public init() { a = nil } }
extension Mixed: Marked where A: Hashable, repeat each T: Hashable { public static var mark: Int { 2 } }
public struct Lone<A> { public init() {} }
extension Lone: Marked where A: Hashable { public static var mark: Int { 3 } }
/// The witness table of T: Marked as the runtime instantiated it, and its mark.
private func table<T>(_ type: T.Type, _ mark: Int) -> UnsafeRawPointer {
    let box = (type as Any.Type) as! any Marked.Type
    precondition(box.mark == mark)
    return withUnsafeBytes(of: box) { $0.load(fromByteOffset: 8, as: UnsafeRawPointer.self) }
}
@_cdecl("pk_marked") public func pkMarked(_ which: Int32) -> UnsafeRawPointer {
    switch which {
    case 0: return table(Tup<Plain, Int>.self, 1)
    case 1: return table(Mixed<Int, Plain, Int, Int>.self, 2)
    default: return table(Lone<Plain>.self, 3)
    }
}
