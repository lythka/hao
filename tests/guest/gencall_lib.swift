// Native generic functions of each call shape (tests/guest/gencall.swift), built with library evolution like
// the system's: each reads its generic argument with the argument type's native witnesses (String(describing:),
// ==), and echo forwards it into its result.
public func describeFree<A: Hashable>(_ a: A, _ tag: Int) -> String { "\(tag) \(String(describing: a)) \(a == a)" }
public func echo<A, B: Equatable>(_ a: A, _ b: B, _ tag: Int) -> A { a }

public struct Box {
    public var tag: Int
    public var seen: String = ""
    public init(tag: Int) { self.tag = tag }
    public init<A>(_ a: A, tag: Int) { self.tag = tag; seen = String(describing: a) }
    public func describe<A>(_ a: A, _ k: Int) -> String { "\(tag).\(k) \(String(describing: a))" }
    public mutating func take<A: Hashable>(_ a: A) -> String { seen = String(describing: a); return "\(seen) \(a == a)" }
    public static func describeStatic<A>(_ a: A, _ k: Int) -> String { "static \(k) \(String(describing: a))" }
}

public final class Holder {
    public let tag: Int
    public init(tag: Int) { self.tag = tag }
    public func describe<A>(_ a: A, _ k: Int) -> String { "holder \(tag).\(k) \(String(describing: a))" }
    public static func describeStatic<A>(_ a: A) -> String { "holder static \(String(describing: a))" }
}

extension String {
    public func describeWith<A>(_ a: A, _ k: Int) -> String { "\(self) \(k) \(String(describing: a))" }
}

// Methods of a generic type and a protocol extension (stage 2): results of the context's and the method's own
// generic parameters and of an associated type.
public struct G<T> {
    public var t: T
    public init(t: T) { self.t = t }
    public func get(_ k: Int) -> T? { t }
    public func m<U>(_ u: U, _ k: Int) -> U? { u }
    public static func s<U>(_ u: U, _ k: Int) -> U? { u }
    public static func absent<U>(_ type: U.Type) -> U? { nil }
}

public protocol Holding { associatedtype Item; var item: Item { get } }
extension Holding { public func firstItem() -> Item? { item } }
public struct Bag<I>: Holding {
    public var item: I
    public init(item: I) { self.item = item }
}

// A metadata-valued field is ordinary self data, not the generic argument's type.
@frozen public struct MetadataCarrier {
    public let metadata: Any.Type
    public init(_ metadata: Any.Type) { self.metadata = metadata }
    @inline(never) public func describe<A>(_ value: A) -> String { String(describing: value) }
}

// Exercise the largest direct self and a signature whose true metadata spills
// past x7. Metadata-valued self words must not become argument type evidence.
@frozen public struct MetadataQuad {
    public var a: Any.Type
    public var b: Any.Type
    public var c: Any.Type
    public var d: Any.Type
    public init(_ a: Any.Type, _ b: Any.Type, _ c: Any.Type, _ d: Any.Type) {
        self.a = a; self.b = b; self.c = c; self.d = d
    }
    @inline(never) public func describe<A>(_ value: A) -> String { String(describing: value) }
    @inline(never) public func spilled<A>(_ value: A, _ a: Int, _ b: Int, _ c: Int, _ d: Int) -> String {
        String(describing: value)
    }
    @inline(never) public mutating func change<A>(_ value: A) -> String {
        a = String??.self
        return String(describing: value)
    }
}

// Standard protocol substitutions must resolve before binding these calls.
@inline(never) public func describeEncodable<A: Encodable>(_ a: A) -> String { String(describing: a) }
@inline(never) public func describeDecodable<A: Decodable>(_ a: A) -> String { String(describing: a) }
@inline(never) public func echoCodable<A: Encodable & Decodable>(_ a: A) -> A { a }
