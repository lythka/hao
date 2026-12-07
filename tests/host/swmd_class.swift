// Types whose standard-library storage classes the class-record fixture
// instantiates (tests/host/swmd_class.c), and the uses it compares between an
// ordinary run and a run where those instantiations are prebuilt records.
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
