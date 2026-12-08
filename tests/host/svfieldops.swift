import Foundation

// Reuse each aggregate plan across changing values, nils and malformed tags.
// Only raw scratch bytes are mutated: no malformed Swift value is destroyed.
// HAO_SV_PRUNE_CHECK compares each call with the unplanned walker, including
// patch ordering, source encodings, capacity failures and refusal provenance.
protocol ClassContract: AnyObject {}
final class Item: ClassContract { let n = 7 }
enum Choice { case first, second, third }
enum Payload { case number(Int), real(Double), empty }
struct Field<T> { var value: T; var anchor: UInt64 = 19 }
struct Node<T> { var anchor: Item = Item(); var value: T }
typealias Walk = @convention(c) (UnsafeRawPointer, UnsafeRawPointer, UnsafeMutableRawPointer, UInt32,
    UnsafeMutablePointer<UnsafeRawPointer?>, Int32, UnsafeRawPointer?, UnsafeMutablePointer<UInt32>) -> Int32
guard CommandLine.arguments.count == 2,
      let lib = dlopen(CommandLine.arguments[1], RTLD_NOW),
      let sym = dlsym(lib, "hao_sv_collect_value_patches"),
      let test = dlsym(lib, "hao_test_switches"), test.load(as: Bool.self) else {
    print("svfieldops requires a TEST_SWITCHES runtime"); exit(2)
}
// The general predicate must not inherit a negative answer from the guest-only
// predicate. Distinct generic instantiations must retain their own payloads and
// XI counts; interleave a negative layout with positive ones on repeated calls.
typealias SingleEnum = @convention(c) (UnsafeRawPointer, UnsafeMutablePointer<UnsafeRawPointer?>,
    UnsafeMutablePointer<UInt32>) -> Int32
let single = unsafeBitCast(dlsym(lib, "hao_sv_single_payload_enum")!, to: SingleEnum.self)
let guestSingle = unsafeBitCast(dlsym(lib, "hao_sv_guest_single_payload_enum")!, to: SingleEnum.self)
enum One<T> { case empty, payload(T) }
enum TwoEmpty<T> { case first, second, payload(T) }
func enumLayout<T, P>(_ type: T.Type, _ payload: P.Type, _ empty: UInt32) {
    let metadata = unsafeBitCast(type, to: UnsafeRawPointer.self)
    let expected = unsafeBitCast(payload, to: UnsafeRawPointer.self)
    var found: UnsafeRawPointer?
    var count: UInt32 = 0
    precondition(guestSingle(metadata, &found, &count) == 0)
    precondition(single(metadata, &found, &count) == 1 && found == expected && count == empty)
}
for _ in 0..<64 {
    enumLayout(One<Item>.self, Item.self, 1)
    enumLayout(TwoEmpty<Item>.self, Item.self, 2)
    enumLayout(One<NSObject>.self, NSObject.self, 1)
    var found: UnsafeRawPointer?
    var count: UInt32 = 0
    precondition(single(unsafeBitCast(One<Int>.self, to: UnsafeRawPointer.self), &found, &count) == 0)
}

// No type or value: no case, and the layout-facts check (HAO_SV_ENUM_CHECK) has nothing to compare.
typealias FixedCase = @convention(c) (UnsafeRawPointer?, UnsafeRawPointer?, UnsafeMutableRawPointer) -> Int32
let fixedCase = unsafeBitCast(dlsym(lib, "hao_sv_discover_fixed_enum_case")!, to: FixedCase.self)
let fixedOut = UnsafeMutableRawPointer.allocate(byteCount: 512, alignment: 16)
fixedOut.initializeMemory(as: UInt8.self, repeating: 0xa5, count: 512)
precondition(fixedCase(nil, nil, fixedOut) == 0)
precondition(fixedCase(unsafeBitCast(One<Item>.self, to: UnsafeRawPointer.self), nil, fixedOut) == 0)
fixedOut.deallocate()

let walk = unsafeBitCast(sym, to: Walk.self)
let patches = UnsafeMutableRawPointer.allocate(byteCount: 8 * 40, alignment: 8)
var calls = 0
var refused = 0
var patched = 0
func exercise<T>(_ label: String, _ value: T, mutate: Bool = true) {
    var field = Field(value: value)
    let size = MemoryLayout<Field<T>>.size
    let raw = UnsafeMutableRawPointer.allocate(byteCount: size, alignment: MemoryLayout<Field<T>>.alignment)
    defer { raw.deallocate() }
    let metadata = unsafeBitCast(Field<T>.self, to: UnsafeRawPointer.self)
    func check() {
        for mode: Int32 in [0, 1, 2, 3, 4, 5] {
            for cap: UInt32 in [0, 1, 8] {
                var unresolved: UnsafeRawPointer?
                var passes: UInt32 = 0
                patches.initializeMemory(as: UInt8.self, repeating: 0, count: 8 * 40)
                let n = walk(metadata, raw, patches, cap, &unresolved, mode, nil, &passes)
                precondition(n < 0 || n <= Int32(cap))
                calls += 1
                refused += n < 0 ? 1 : 0
                patched += n > 0 ? Int(n) : 0
            }
        }
    }
    withUnsafePointer(to: &field) { source in
        raw.copyMemory(from: source, byteCount: size)
        check()
        if mutate {
            // Exhaust the byte discriminator space at every byte of T.
            // The original valid value stays alive throughout all walks.
            for offset in 0..<min(MemoryLayout<T>.size, 24) {
                for byte in UInt16(0)...255 {
                    raw.copyMemory(from: source, byteCount: size)
                    raw.storeBytes(of: UInt8(byte), toByteOffset: offset, as: UInt8.self)
                    check()
                }
            }
        }
        raw.copyMemory(from: source, byteCount: size)
        check() // a rejected value must not poison the cached operation
    }
    print("field \(label) checked")
}
// A class-bound witness treats conformance words as owned opaque storage.
// Publication must still reject a missing conformance table in the same bytes.
func classBoundModes(_ value: any ClassContract) {
    var v = value
    let raw = UnsafeMutableRawPointer.allocate(byteCount: MemoryLayout<any ClassContract>.size, alignment: 8)
    defer { raw.deallocate() }
    withUnsafePointer(to: &v) { raw.copyMemory(from: $0, byteCount: MemoryLayout<any ClassContract>.size) }
    raw.storeBytes(of: UInt64(0), toByteOffset: 8, as: UInt64.self)
    let metadata = unsafeBitCast((any ClassContract).self, to: UnsafeRawPointer.self)
    for mode: Int32 in [0, 1, 2, 3, 4, 5] {
        var unresolved: UnsafeRawPointer?
        var passes: UInt32 = 0
        let n = walk(metadata, raw, patches, 8, &unresolved, mode, nil, &passes)
        precondition(mode & 1 == 0 ? n == -1 : n == 0)
        calls += 1
        refused += n < 0 ? 1 : 0
    }
}
let object = Item()
classBoundModes(object)
exercise("existential.object", object as AnyObject)
exercise("existential.class-bound", object as any ClassContract, mutate: false)
exercise("existential.opaque-inner-nil", Optional<Optional<Item>>.none as Any, mutate: false)
exercise("existential.class-bound.outer-none", Optional<Optional<any ClassContract>>.none, mutate: false)

exercise("object.outer-none", Optional<Optional<Item>>.none)
exercise("object.inner-none", Optional<Optional<Item>>.some(nil))
exercise("object.some", Optional<Optional<Item>>.some(object), mutate: false)
exercise("two.outer-nils", (Optional<Optional<Item>>.none, Optional<Optional<Item>>.none), mutate: false)
exercise("bool.none", Optional<Optional<Bool>>.none)
exercise("bool.some", Optional<Optional<Bool>>.some(true))
exercise("choice.none", Optional<Choice>.none)
exercise("choice.some", Optional<Choice>.some(.third))
exercise("pod.none", Optional<Double>.none)
exercise("pod.some", Optional<Double>.some(2.5))
exercise("enum.empty", Payload.empty)
exercise("enum.number", Payload.number(3))
exercise("enum.real", Payload.real(1.25))
exercise("function.none", Optional<Optional<() -> Int>>.none)
exercise("function.some", Optional<Optional<() -> Int>>.some({ 42 }), mutate: false)
exercise("string.small", "hello")
exercise("string.large", String(repeating: "x", count: 100), mutate: false)
// Present optionals whose payloads require an aggregate plan, followed by
// another optional. Reuse the outer plan across inactive and malformed bytes.
let pair = (Optional<Optional<Item>>.none, Optional<Optional<Item>>.none)
exercise("aggregate.none", Optional<Node<(Item??, Item??)>>.none)
exercise("aggregate.some", Optional.some(Node(value: pair)))
exercise("aggregate.nested", Optional.some(Node(value: Optional.some(Node(value: pair)))))
exercise("string.optional", Optional.some(Field(value: "hello")))

// Each optional adds one native-stack frame; plain aggregate levels do not.
// Cross both the eager-plan construction cap and the execution nesting cap.
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func nested<T>(_ value: T, _ left: Int, _ depth: Int) {
    if left > 0 { nested(Optional.some(Node(value: value)), left - 1, depth); return }
    exercise("nested.\(depth)", value, mutate: false)
}
for depth in [1, 8, 16, 17, 30, 31, 32, 33] { nested(pair, depth, depth) }
precondition(refused > 0 && patched > 0)
print("svfieldops: PASS calls=\(calls) refused=\(refused) patches=\(patched)")
