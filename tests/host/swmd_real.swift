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
public final class FixedClass { public var n = 3; public init() {} }   // no metadata initialization
@_cdecl("fix_fixed_class") public func fixedClass() -> UnsafeRawPointer {
    let object = FixedClass()
    return unsafeBitCast(type(of: object) as AnyClass, to: UnsafeRawPointer.self)
}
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

// First requests (provider version 3, tests/host/swmd_real.c "first-*"): each
// record's type has a same-layout twin whose instantiation is the template
// its candidate is made from. Imported C types (swmd_real_c.h) are the
// foreign arguments: this library's own copies of their metadata.
public struct Plain3 { public var a: Int; public var s: String }
public struct Plain3T { public var a: Int; public var s: String }
public struct Late3 { public var url: URL; public var n: Int }
public struct Late3T { public var url: URL; public var n: Int }
public struct Late4 { public var url: URL; public var n: Int }
public struct Late4T { public var url: URL; public var n: Int }
public struct Late5 { public var url: URL; public var n: Int }
public struct Late5T { public var url: URL; public var n: Int }
public struct Late6 { public var url: URL; public var n: Int }
public struct Late6T { public var url: URL; public var n: Int }
// A protocol whose conformances are static witness tables (no base protocol,
// no associated conformance): a witness argument the record can name.
public protocol Tagged { static var tag: Int { get } }
public struct Late7: Tagged { public var url: URL; public var n: Int; public static var tag: Int { 7 } }
public struct Late7T: Tagged { public var url: URL; public var n: Int; public static var tag: Int { 70 } }
public struct Keyed<T: Tagged> { public var v: T; public var n: Int; public init(_ v: T, _ n: Int) { self.v = v; self.n = n }
                                  public var tag: Int { T.tag } }

@_cdecl("fix_plain3") public func fixPlain3() -> UnsafeRawPointer { raw(Plain3.self) }
@_cdecl("fix_pair_plain3") public func fixPairPlain3() -> UnsafeRawPointer { raw(Pair<Plain3>.self) }
@_cdecl("fix_pair_plain3t") public func fixPairPlain3T() -> UnsafeRawPointer { raw(Pair<Plain3T>.self) }
@_cdecl("fix_late3") public func fixLate3() -> UnsafeRawPointer { raw(Late3.self) }
@_cdecl("fix_pair_late3") public func fixPairLate3() -> UnsafeRawPointer { raw(Pair<Late3>.self) }
@_cdecl("fix_pair_late3t") public func fixPairLate3T() -> UnsafeRawPointer { raw(Pair<Late3T>.self) }
@_cdecl("fix_late4") public func fixLate4() -> UnsafeRawPointer { raw(Late4.self) }
@_cdecl("fix_pair_late4") public func fixPairLate4() -> UnsafeRawPointer { raw(Pair<Late4>.self) }
@_cdecl("fix_pair_pair_late4") public func fixPairPairLate4() -> UnsafeRawPointer { raw(Pair<Pair<Late4>>.self) }
@_cdecl("fix_pair_late4t") public func fixPairLate4T() -> UnsafeRawPointer { raw(Pair<Late4T>.self) }
@_cdecl("fix_pair_pair_late4t") public func fixPairPairLate4T() -> UnsafeRawPointer { raw(Pair<Pair<Late4T>>.self) }
@_cdecl("fix_late5") public func fixLate5() -> UnsafeRawPointer { raw(Late5.self) }
@_cdecl("fix_pair_late5") public func fixPairLate5() -> UnsafeRawPointer { raw(Pair<Late5>.self) }
@_cdecl("fix_pair_late5t") public func fixPairLate5T() -> UnsafeRawPointer { raw(Pair<Late5T>.self) }
@_cdecl("fix_late6") public func fixLate6() -> UnsafeRawPointer { raw(Late6.self) }
@_cdecl("fix_pair_late6") public func fixPairLate6() -> UnsafeRawPointer { raw(Pair<Late6>.self) }
@_cdecl("fix_pair_late6t") public func fixPairLate6T() -> UnsafeRawPointer { raw(Pair<Late6T>.self) }
@_cdecl("fix_late7") public func fixLate7() -> UnsafeRawPointer { raw(Late7.self) }
@_cdecl("fix_keyed_late7") public func fixKeyedLate7() -> UnsafeRawPointer { raw(Keyed<Late7>.self) }
@_cdecl("fix_keyed_late7t") public func fixKeyedLate7T() -> UnsafeRawPointer { raw(Keyed<Late7T>.self) }
@_cdecl("fix_cpoint") public func fixCPoint() -> UnsafeRawPointer { raw(swmd_c_point.self) }
@_cdecl("fix_pair_cpoint") public func fixPairCPoint() -> UnsafeRawPointer { raw(Pair<swmd_c_point>.self) }
@_cdecl("fix_pair_cpoint2") public func fixPairCPoint2() -> UnsafeRawPointer { raw(Pair<swmd_c_point2>.self) }
@_cdecl("fix_cmode") public func fixCMode() -> UnsafeRawPointer { raw(swmd_c_mode.self) }
@_cdecl("fix_pair_cmode") public func fixPairCMode() -> UnsafeRawPointer { raw(Pair<swmd_c_mode>.self) }
@_cdecl("fix_pair_cmode2") public func fixPairCMode2() -> UnsafeRawPointer { raw(Pair<swmd_c_mode2>.self) }

// Behaviour of the first-request types, compared with a run without admission.
@_cdecl("fix_first_behaviour") public func fixFirstBehaviour() {
    let u = URL(string: "https://example.com/b")!
    var p = Pair(Plain3(a: 1, s: "one"), 2); let q = p; p.first.a += 5
    print("plain3: \(p.first.a) \(q.first.a) \(p.first.s) \(String(describing: Pair<Plain3>.self)) \(MemoryLayout<Pair<Plain3>>.size)")
    let l3 = Pair(Late3(url: u, n: 3), 4)
    print("late3: \(l3.first.url.lastPathComponent) \(l3.first.n) \(l3.count) \(String(describing: type(of: l3)))")
    let l4 = Pair(Pair(Late4(url: u, n: 6), 7), 8)
    let any4: Any = l4
    print("late4: \(l4.first.first.n) \(l4.first.count) \(l4.count) \((any4 as? Pair<Pair<Late4>>) != nil) \(String(describing: type(of: l4)))")
    let l5 = [Pair(Late5(url: u, n: 9), 10), Pair(Late5(url: u, n: 11), 12)]
    print("late5: \(l5.map { $0.first.n + $0.count }) \(String(describing: Pair<Late5>.self))")
    let l6 = Pair(Late6(url: u, n: 13), 14)
    print("late6: \(l6.first.n) \(l6.count) \(MemoryLayout.size(ofValue: l6))")
    let k = Keyed(Late7(url: u, n: 15), 16)
    let anyK: Any = k
    print("keyed: \(k.v.n) \(k.n) \(k.tag) \((anyK as? Keyed<Late7>)?.tag ?? -1) \(String(describing: type(of: k)))")
    let c = Pair(swmd_c_point(x: 17, y: 18), 19)
    print("cpoint: \(c.first.x) \(c.first.y) \(c.count) \(String(describing: type(of: c)))")
    let b = swmd_c_mode(rawValue: 1)!
    let m = Pair(b, 20)
    print("cmode: \(m.first == b) \(m.first.rawValue) \(m.count) \(String(describing: type(of: m)))")
}

// Sixty-four fixed structs of one layout (and its template ST): per-decision cost over many first requests.
public struct ST { public var a: Int }
public struct S0 { public var a: Int }
public struct S1 { public var a: Int }
public struct S2 { public var a: Int }
public struct S3 { public var a: Int }
public struct S4 { public var a: Int }
public struct S5 { public var a: Int }
public struct S6 { public var a: Int }
public struct S7 { public var a: Int }
public struct S8 { public var a: Int }
public struct S9 { public var a: Int }
public struct S10 { public var a: Int }
public struct S11 { public var a: Int }
public struct S12 { public var a: Int }
public struct S13 { public var a: Int }
public struct S14 { public var a: Int }
public struct S15 { public var a: Int }
public struct S16 { public var a: Int }
public struct S17 { public var a: Int }
public struct S18 { public var a: Int }
public struct S19 { public var a: Int }
public struct S20 { public var a: Int }
public struct S21 { public var a: Int }
public struct S22 { public var a: Int }
public struct S23 { public var a: Int }
public struct S24 { public var a: Int }
public struct S25 { public var a: Int }
public struct S26 { public var a: Int }
public struct S27 { public var a: Int }
public struct S28 { public var a: Int }
public struct S29 { public var a: Int }
public struct S30 { public var a: Int }
public struct S31 { public var a: Int }
public struct S32 { public var a: Int }
public struct S33 { public var a: Int }
public struct S34 { public var a: Int }
public struct S35 { public var a: Int }
public struct S36 { public var a: Int }
public struct S37 { public var a: Int }
public struct S38 { public var a: Int }
public struct S39 { public var a: Int }
public struct S40 { public var a: Int }
public struct S41 { public var a: Int }
public struct S42 { public var a: Int }
public struct S43 { public var a: Int }
public struct S44 { public var a: Int }
public struct S45 { public var a: Int }
public struct S46 { public var a: Int }
public struct S47 { public var a: Int }
public struct S48 { public var a: Int }
public struct S49 { public var a: Int }
public struct S50 { public var a: Int }
public struct S51 { public var a: Int }
public struct S52 { public var a: Int }
public struct S53 { public var a: Int }
public struct S54 { public var a: Int }
public struct S55 { public var a: Int }
public struct S56 { public var a: Int }
public struct S57 { public var a: Int }
public struct S58 { public var a: Int }
public struct S59 { public var a: Int }
public struct S60 { public var a: Int }
public struct S61 { public var a: Int }
public struct S62 { public var a: Int }
public struct S63 { public var a: Int }
@_cdecl("fix_pair_st") public func fixPairST() -> UnsafeRawPointer { raw(Pair<ST>.self) }

// A generic class record admitted at its first request (or at launch with a version 2 provider):
// _ContiguousArrayStorage<Plain3>, the case "first-class" of tests/host/swmd_real.c.
@_cdecl("fix_class3_behaviour") public func fixClass3Behaviour() {
    var a = [Plain3(a: 1, s: "one")]
    a.append(Plain3(a: 2, s: "two"))
    var b = a
    b[0].a = 9
    let ns = a as NSArray
    let object = unsafeBitCast(a, to: AnyObject.self)
    print("class3: \(a.count) \(a[0].a) \(b[0].a) \(ns.count) \((ns.object(at: 1) as? Plain3)?.s ?? "-") "
          + "\(NSStringFromClass(object_getClass(object)!)) \(object.responds(to: #selector(NSArray.object(at:)))) "
          + "super \(NSStringFromClass(class_getSuperclass(object_getClass(object)!)!))")
}

// A second class key for the cold concurrent first requests of tests/host/swmd_real.c
// ("first-class-cold", "first-class-many"): _ContiguousArrayStorage<Plain4>.
public struct Plain4 { public var a: Int; public var s: String }
@_cdecl("fix_plain4") public func fixPlain4() -> UnsafeRawPointer { raw(Plain4.self) }
@_cdecl("fix_class4_behaviour") public func fixClass4Behaviour() {
    var a = [Plain4(a: 3, s: "three")]
    a.append(Plain4(a: 4, s: "four"))
    let object = unsafeBitCast(a, to: AnyObject.self)
    print("class4: \(a.count) \(a[1].s) \(((a as NSArray).object(at: 0) as? Plain4)?.a ?? -1) "
          + "\(NSStringFromClass(object_getClass(object)!)) \(object.responds(to: #selector(NSArray.object(at:))))")
}
