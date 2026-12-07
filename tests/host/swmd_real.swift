// Real Swift types for tests/host/swmd_real.c: the generic records admission
// registers through the actual Swift runtime, and types whose metadata the
// runtime initializes in place (singleton initialization) because a stored
// field has a resilient type from another module (Foundation's URL).
import Foundation

// Two argument types of one layout: an instantiation over the second is the
// template the test copies to make a candidate for the first.
public struct Plain { public var a: Int; public var s: String; public init(_ a: Int, _ s: String) { self.a = a; self.s = s } }
public struct Plain2 { public var a: Int; public var s: String; public init(_ a: Int, _ s: String) { self.a = a; self.s = s } }
public struct Pair<T> { public var first: T; public var count: Int; public init(_ first: T, _ count: Int) { self.first = first; self.count = count } }

// Singleton (in-place) metadata initialization.
public struct LateStruct { public var url: URL; public var n: Int }
public struct LateStruct2 { public var url: URL; public var n: Int }
public enum LateEnum { case link(URL), none }
public class LateBase { public var url: URL; public init(_ u: URL) { url = u } }
public class LateRoot { public var url: URL; public var k = 5; public init(_ u: URL) { url = u } }
public final class LateSub: LateBase { public var extra = 7; public override init(_ u: URL) { super.init(u) } }
public final class LateResilient: JSONDecoder, @unchecked Sendable { public var tag = 3 }   // resilient superclass: relocated

private func raw(_ t: Any.Type) -> UnsafeRawPointer { unsafeBitCast(t, to: UnsafeRawPointer.self) }

// Metadata through the normal accessors (these run initialization).
@_cdecl("fix_plain") public func fixPlain() -> UnsafeRawPointer { raw(Plain.self) }
@_cdecl("fix_pair_plain") public func fixPairPlain() -> UnsafeRawPointer { raw(Pair<Plain>.self) }
@_cdecl("fix_pair_plain2") public func fixPairPlain2() -> UnsafeRawPointer { raw(Pair<Plain2>.self) }
@_cdecl("fix_late_struct") public func fixLateStruct() -> UnsafeRawPointer { raw(LateStruct.self) }
@_cdecl("fix_late_enum") public func fixLateEnum() -> UnsafeRawPointer { raw(LateEnum.self) }
@_cdecl("fix_late_root") public func fixLateRoot() -> UnsafeRawPointer { raw(LateRoot.self) }
@_cdecl("fix_late_sub") public func fixLateSub() -> UnsafeRawPointer { raw(LateSub.self) }
@_cdecl("fix_late_resilient") public func fixLateResilient() -> UnsafeRawPointer { raw(LateResilient.self) }
@_cdecl("fix_pair_late") public func fixPairLate() -> UnsafeRawPointer { raw(Pair<LateStruct>.self) }
@_cdecl("fix_pair_late2") public func fixPairLate2() -> UnsafeRawPointer { raw(Pair<LateStruct2>.self) }
@_cdecl("fix_pair_base") public func fixPairBase() -> UnsafeRawPointer { raw(Pair<LateBase>.self) }
@_cdecl("fix_pair_late_root") public func fixPairLateRoot() -> UnsafeRawPointer { raw(Pair<LateRoot>.self) }

// Behaviour of the types, printed one line each; the test compares the
// lines of a run where admission supplied the metadata with a run where it
// did not.
@_cdecl("fix_behaviour") public func fixBehaviour() {
    var p = Pair(Plain(4, "four"), 2)
    let q = p
    p.first.a += 1
    print("pair: \(p.first.a) \(p.first.s) \(p.count) copy \(q.first.a) \(MemoryLayout<Pair<Plain>>.size) \(String(describing: Pair<Plain>.self))")
    let u = URL(string: "https://example.com/a")!
    let l = Pair(LateStruct(url: u, n: 9), 1)
    print("late: \(l.first.url.lastPathComponent) \(l.first.n) \(MemoryLayout<Pair<LateStruct>>.size) \(String(describing: Pair<LateStruct>.self))")
    let r = Pair(LateRoot(u), 3)
    let any: Any = r
    print("root: \(r.first.k) \((any as? Pair<LateRoot>) != nil) \(String(describing: type(of: r.first)))")
    let s: LateBase = LateSub(u)
    print("sub: \((s as? LateSub)?.extra ?? -1) \(s is LateSub) \(NSStringFromClass(type(of: s))) super \(NSStringFromClass(class_getSuperclass(LateSub.self)!))")
    print("enum: \(String(describing: LateEnum.link(u)).contains("example")) \(MemoryLayout<LateEnum>.size > 0)")
    print("resilient: \(LateResilient().tag) \((LateResilient() as AnyObject).isKind(of: JSONDecoder.self))")
}

// A generic class record (_ContiguousArrayStorage<Plain>) admitted through the
// runtime's own code (tests/host/swmd_real_prod.c, swmd_real_class_admit).
@_cdecl("fix_plain2") public func fixPlain2() -> UnsafeRawPointer { raw(Plain2.self) }
/// The class of a [Plain]'s storage object, after using it.
@_cdecl("fix_plain_array_class") public func fixPlainArrayClass() -> UnsafeRawPointer {
    var a = [Plain(1, "one")]
    a.append(Plain(2, "two"))
    precondition(a.count == 2)
    return unsafeBitCast(object_getClass(unsafeBitCast(a, to: AnyObject.self))!, to: UnsafeRawPointer.self)
}
@_cdecl("fix_class_behaviour") public func fixClassBehaviour() {
    var a = [Plain(1, "one")]
    a.append(Plain(2, "two"))
    var b = a
    b[0].a = 9
    let ns = a as NSArray
    let object = unsafeBitCast(a, to: AnyObject.self)
    let back = (a as AnyObject) as? [Plain]
    print("class: \(a.count) \(a[0].a) \(b[0].a) \(ns.count) \((ns.object(at: 1) as? Plain)?.s ?? "-") \(back?.count ?? -1) "
          + "\(NSStringFromClass(object_getClass(object)!)) \(object.responds(to: #selector(NSArray.object(at:)))) "
          + "super \(NSStringFromClass(class_getSuperclass(object_getClass(object)!)!))")
}

// One object of each other kind, as the runtime makes it (the shape case of tests/host/swmd_real.c).
public protocol KindP {}
extension Plain: KindP {}
@_cdecl("fix_kind_tuple") public func fixKindTuple() -> UnsafeRawPointer { raw((a: Int, b: Plain).self) }
@_cdecl("fix_kind_function") public func fixKindFunction() -> UnsafeRawPointer { raw(((Plain) -> Int).self) }
@_cdecl("fix_kind_existential") public func fixKindExistential() -> UnsafeRawPointer { raw((any KindP).self) }
@_cdecl("fix_kind_class_existential") public func fixKindClassExistential() -> UnsafeRawPointer { raw((any NSObject & KindP).self) }
@_cdecl("fix_kind_metatype") public func fixKindMetatype() -> UnsafeRawPointer { raw(Plain.Type.self) }
@_cdecl("fix_kind_wrapper") public func fixKindWrapper() -> UnsafeRawPointer { raw(NSObject.self as Any.Type) }
@_cdecl("fix_int") public func fixInt() -> UnsafeRawPointer { raw(Int.self) }
