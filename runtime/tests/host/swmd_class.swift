// Types whose standard-library storage classes the class-record fixture
// instantiates (tests/host/swmd_class.c), and the uses it compares between an
// ordinary run and a run where those instantiations are prebuilt records.
// Also generic classes of this library: Holder<T> (no stored properties of its
// own, a non-generic Swift superclass: a record the checker accepts, and a
// Swift subclass of one instantiation), Stored<T> and Fields<T> (stored properties), and
// the kinds it refuses: a generic superclass, an Objective-C ancestor, a resilient
// superclass, an actor, a root class.
import Foundation

public struct Point: Hashable { public var x: Int; public var y: Double }
public enum Mode: Hashable { case on, off(Int) }
public final class Item: Hashable {
    public let id: Int
    public init(_ id: Int) { self.id = id }
    public static func == (a: Item, b: Item) -> Bool { a.id == b.id }
    public func hash(into h: inout Hasher) { h.combine(id) }
}

@_cdecl("swmd_class_point") public func pointMetadata() -> UnsafeRawPointer { unsafeBitCast(Point.self, to: UnsafeRawPointer.self) }
@_cdecl("swmd_class_mode") public func modeMetadata() -> UnsafeRawPointer { unsafeBitCast(Mode.self, to: UnsafeRawPointer.self) }
@_cdecl("swmd_class_item") public func itemMetadata() -> UnsafeRawPointer { unsafeBitCast(Item.self, to: UnsafeRawPointer.self) }

/// The class of a collection's storage object (Array, Set and Dictionary are one reference to it).
private func storageClass<C>(_ collection: C) -> UnsafeRawPointer {
    precondition(MemoryLayout<C>.size == 8)
    let object = unsafeBitCast(collection, to: AnyObject.self)
    return unsafeBitCast(object_getClass(object)!, to: UnsafeRawPointer.self)
}

/// The uses: element storage, copy-on-write, bridging to NSArray/NSSet/NSDictionary,
/// casts through AnyObject, Objective-C messaging, release. EXPECT names the
/// storage classes a run should have used (prebuilt addresses), or nil.
@_cdecl("swmd_class_exercise") public func exercise(_ array: UnsafeRawPointer?, _ set: UnsafeRawPointer?,
                                                    _ dictionary: UnsafeRawPointer?) -> Int32 {
    var failures: Int32 = 0
    func check(_ ok: Bool, _ what: String) { if !ok { print("FAIL: \(what)"); failures += 1 } }
    var points = [Point(x: 1, y: 2), Point(x: 3, y: 4)]
    points.append(Point(x: 5, y: 6))
    var copy = points; copy[0].x = 9
    check(points[0].x == 1 && copy[0].x == 9 && points.count == 3, "array copy on write")
    let nsArray = points as NSArray
    check(nsArray.count == 3, "array bridged count")
    check((nsArray.object(at: 2) as? Point) == Point(x: 5, y: 6), "array bridged element")
    if let array { check(storageClass(points) == array, "array storage class is the record") }
    let modes: Set<Mode> = [.on, .off(1), .off(2)]
    check(modes.contains(.off(2)) && modes.count == 3, "set membership")
    let nsSet = modes as NSSet
    check(nsSet.count == 3 && nsSet.contains(Mode.on), "set bridged")
    if let set { check(storageClass(modes) == set, "set storage class is the record") }
    var table: [Item: Point] = [Item(1): Point(x: 1, y: 1), Item(2): Point(x: 2, y: 2)]
    table[Item(3)] = Point(x: 3, y: 3)
    check(table[Item(2)] == Point(x: 2, y: 2) && table.count == 3, "dictionary lookup")
    let nsDictionary = table as NSDictionary
    check(nsDictionary.count == 3, "dictionary bridged")
    if let dictionary { check(storageClass(table) == dictionary, "dictionary storage class is the record") }
    let anyObject: AnyObject = points as AnyObject
    check((anyObject as? [Point]) == points, "AnyObject cast back to [Point]")
    check((anyObject as! NSObjectProtocol).responds(to: #selector(NSArray.object(at:))), "Objective-C messaging")
    let described = (anyObject as! NSObject).description
    check(described.contains("Point"), "description through Objective-C")
    var released: [Point]? = Array(repeating: Point(x: 0, y: 0), count: 100)
    released = nil
    check(released == nil, "release")
    print("exercise: \(failures == 0 ? "ok" : "\(failures) failures") \(String(reflecting: type(of: points)))")
    return failures
}

/// The mangled name Swift's prespecialization lookup uses for a type, with "$s".
@_cdecl("swmd_class_mangled") public func mangled(_ type: UnsafeRawPointer) -> UnsafeMutablePointer<CChar> {
    strdup("$s" + (_mangledTypeName(unsafeBitCast(type, to: Any.Type.self)) ?? "?"))
}

// ---- generic classes of this library ----

open class SwmdBase {
    public nonisolated(unsafe) static var deinits = 0
    public init() {}
    open func f() -> Int { 1 }
    open func name() -> String { "base" }
}
public protocol Tagged { func tag() -> String }
open class Holder<T>: SwmdBase {
    public override init() { super.init() }
    open override func f() -> Int { 2 }
    open func g(_ x: T) -> String { "g(\(x))" }
    deinit { SwmdBase.deinits += 1 }
}
extension Holder: Tagged { public func tag() -> String { "holder<\(T.self)>" } }
/// A non-generic Swift subclass of one instantiation: its superclass is the record.
public final class SubOfRecord: Holder<Point> {
    public override func f() -> Int { 3 }
}
// Stored properties of its own.
public struct Nothing { public init() {} }
open class Fields<T>: SwmdBase {
    public var first: UInt8 = 1
    public var none = Nothing()
    public var value: T?
    public var flag = true
    public var name = "n"
    public override init() { value = nil; super.init() }
}
open class Stored<T>: SwmdBase {
    public var value: T?
    public override init() { value = nil; super.init() }
}
// Refused kinds.
open class DerivedGeneric<T>: Holder<T> {}
open class ObjCAncestor<T>: NSObject {}
open class ResilientAncestor<T>: JSONDecoder, @unchecked Sendable {}
public actor GenericActor<T> { public init() {} }
// No superclass of its own: Swift's root object class.
open class RootGeneric<T> {
    public var small: Int8 = 3
    public var value: T?
    public init() { value = nil }
    open func count() -> Int { 1 }
    deinit { SwmdBase.deinits += 1 }
}

/// Instantiations requested in Swift (for the refused kinds, so the C side compares
/// against what the runtime built).
@_cdecl("swmd_class_refused") public func refusedKinds(_ out: UnsafeMutablePointer<UnsafeRawPointer>) -> Int32 {
    let types: [AnyClass] = [DerivedGeneric<Point>.self, ObjCAncestor<Point>.self,
                             ResilientAncestor<Point>.self]
    for i in types.indices { out[i] = unsafeBitCast(types[i], to: UnsafeRawPointer.self) }
    return Int32(types.count)
}

/// The uses of Holder<Point> and its subclass, compared between an ordinary run and one on a published
/// record (EXPECT: its address). Swift dispatch, casts, conformance, the Objective-C view (superclass,
/// isKind, responds, name, a runtime subclass the object is moved to and back, as KVO does), Mirror,
/// weak references and deinit.
@_cdecl("swmd_class_holder") public func holderExercise(_ expect: UnsafeRawPointer?) -> Int32 {
    var failures: Int32 = 0
    func check(_ ok: Bool, _ what: String) { if !ok { print("FAIL: \(what)"); failures += 1 } }
    let deinitsBefore = SwmdBase.deinits
    var h: Holder<Point>? = Holder<Point>()
    let cls: AnyClass = type(of: h!)
    if let expect { check(unsafeBitCast(cls, to: UnsafeRawPointer.self) == expect, "Holder<Point> is the record") }
    check(h!.f() == 2 && h!.g(Point(x: 1, y: 2)) == "g(Point(x: 1, y: 2.0))", "vtable dispatch")
    let base: SwmdBase = h!
    check(base.f() == 2 && base is Holder<Point> && !(base is Holder<Int>) && (base as? Holder<Point>) === h, "casts")
    let any: Any = h!
    check((any as? Tagged)?.tag() == "holder<Point>", "conformance through Any")
    let object = h! as AnyObject
    check(object.isKind(of: SwmdBase.self) && object.isKind(of: cls) && !object.isKind(of: Holder<Int>.self), "isKind(of:)")
    check(object.responds(to: #selector(NSObjectProtocol.isKind(of:))), "responds(to:)")
    check(class_getSuperclass(cls) == SwmdBase.self, "Objective-C superclass")
    let name = NSStringFromClass(cls)
    check(NSClassFromString(name) == cls, "NSClassFromString(\(name))")
    // A Swift subclass of the instantiation.
    var sub: SubOfRecord? = SubOfRecord()
    check(sub!.f() == 3 && sub!.g(Point(x: 0, y: 0)) == "g(Point(x: 0, y: 0.0))", "subclass dispatch")
    check(class_getSuperclass(SubOfRecord.self) == cls, "subclass's superclass is the instantiation")
    check((sub! as SwmdBase) is Holder<Point> && (sub! as Any as? Tagged)?.tag() == "holder<Point>", "subclass casts")
    check(Mirror(reflecting: sub!).superclassMirror?.subjectType == Holder<Point>.self, "Mirror")
    // An Objective-C runtime subclass, the object moved to it and back.
    let observed: AnyClass? = objc_allocateClassPair(cls, "SwmdHolderObserved", 0)
    check(observed != nil, "runtime subclass")
    if let observed {
        objc_registerClassPair(observed)
        object_setClass(object, observed)
        check(object.isKind(of: cls) && object.isKind(of: SwmdBase.self) && class_getSuperclass(observed) == cls,
              "object moved to a runtime subclass")
        object_setClass(object, cls)
        check(h!.f() == 2, "moved back")
        objc_disposeClassPair(observed)
    }
    h = nil; sub = nil
    // Weak references and deinit, on objects nothing else holds.
    weak var weakHolder: Holder<Point>?
    weak var weakSub: SubOfRecord?
    func make() { let x = Holder<Point>(), y = SubOfRecord(); weakHolder = x; weakSub = y; check(weakHolder != nil, "weak") }
    make()
    check(weakHolder == nil && weakSub == nil && SwmdBase.deinits >= deinitsBefore + 2, "deinit")
    print("holder: \(failures == 0 ? "ok" : "\(failures) failures") \(name) \(String(reflecting: cls))")
    return failures
}

/// The uses of Fields<Point> (stored properties), ordinary or on a published record: every field through
/// its accessor, through the Objective-C view of its ivars, through Mirror, in a runtime subclass, and deinit.
@_cdecl("swmd_class_fields") public func fieldsExercise(_ expect: UnsafeRawPointer?) -> Int32 {
    var failures: Int32 = 0
    func check(_ ok: Bool, _ what: String) { if !ok { print("FAIL: \(what)"); failures += 1 } }
    let a = Fields<Point>(), b = Fields<Point>()
    let cls: AnyClass = type(of: a)
    if let expect { check(unsafeBitCast(cls, to: UnsafeRawPointer.self) == expect, "Fields<Point> is the record") }
    a.value = Point(x: 7, y: 8); a.first = 200; a.flag = false; a.name = String(repeating: "long", count: 20)
    check(a.value == Point(x: 7, y: 8) && a.first == 200 && !a.flag && a.name.count == 80, "fields written")
    check(b.value == nil && b.first == 1 && b.flag && b.name == "n" && a.f() == 1, "another instance untouched")
    var count: UInt32 = 0
    let ivars = class_copyIvarList(cls, &count)
    var names: [String] = []
    for i in 0..<Int(count) {
        names.append("\(String(cString: ivar_getName(ivars![i])!))@\(ivar_getOffset(ivars![i]))")
    }
    free(ivars)
    check(count == 5 && class_getInstanceSize(cls) >= 40, "Objective-C ivars")
    check(Mirror(reflecting: a).children.map { $0.label ?? "" } == ["first", "none", "value", "flag", "name"], "Mirror")
    let sub: AnyClass? = objc_allocateClassPair(cls, "SwmdFieldsObserved", 0)
    if let sub {
        objc_registerClassPair(sub)
        object_setClass(a, sub)
        check(a.value == Point(x: 7, y: 8) && a.name.count == 80, "fields in a runtime subclass")
        object_setClass(a, cls)
        objc_disposeClassPair(sub)
    } else { check(false, "runtime subclass") }
    final class Token {}
    weak var token: Token?
    func hold() { let t = Token(); token = t; let f = Fields<Any>(); f.value = t; check(token != nil, "held") }
    hold()
    check(token == nil, "deinit releases fields")
    print("fields: \(failures == 0 ? "ok" : "\(failures) failures") \(names.joined(separator: " ")) \(class_getInstanceSize(cls))")
    return failures
}

/// The uses of RootGeneric<Point> (no superclass), ordinary or on a published record.
@_cdecl("swmd_class_root") public func rootExercise(_ expect: UnsafeRawPointer?) -> Int32 {
    var failures: Int32 = 0
    func check(_ ok: Bool, _ what: String) { if !ok { print("FAIL: \(what)"); failures += 1 } }
    final class Sub: RootGeneric<Point> { override func count() -> Int { super.count() + 1 } }
    let before = SwmdBase.deinits
    func use() {
        let a = RootGeneric<Point>(), b: RootGeneric<Point> = Sub()
        if let expect { check(unsafeBitCast(type(of: a) as AnyClass, to: UnsafeRawPointer.self) == expect, "RootGeneric<Point> is the record") }
        a.value = Point(x: 5, y: 6); a.small = -7
        check(a.value == Point(x: 5, y: 6) && a.small == -7 && b.value == nil && b.small == 3, "fields")
        check(a.count() == 1 && b.count() == 2 && b is Sub && !(a is Sub), "dispatch and casts")
        let object = a as AnyObject
        check(object.isKind(of: RootGeneric<Point>.self) && !object.isKind(of: RootGeneric<Int>.self), "isKind(of:)")
        check(String(describing: class_getSuperclass(type(of: a))!).contains("SwiftObject"), "Objective-C superclass")
        check(Mirror(reflecting: a).children.map { $0.label ?? "" } == ["small", "value"], "Mirror")
    }
    use()
    check(SwmdBase.deinits == before + 2, "deinit")
    print("root: \(failures == 0 ? "ok" : "\(failures) failures") \(class_getInstanceSize(RootGeneric<Point>.self)) \(NSStringFromClass(RootGeneric<Point>.self))")
    return failures
}
