import Foundation

// Reuse each aggregate plan across changing values, nils and malformed tags.
// Only raw scratch bytes are mutated: no malformed Swift value is destroyed.
// HAO_SV_PRUNE_CHECK compares each call with the unplanned walker, including
// patch ordering, source encodings, capacity failures and refusal classes.
final class Item { let n = 7 }
enum Choice { case first, second, third }
enum Payload { case number(Int), real(Double), empty }
struct Field<T> { var value: T; var anchor: UInt64 = 19 }
typealias Walk = @convention(c) (UnsafeRawPointer, UnsafeRawPointer, UnsafeMutableRawPointer, UInt32,
    UnsafeMutablePointer<UnsafeRawPointer?>, Int32, UnsafeRawPointer?, UnsafeMutablePointer<UInt32>) -> Int32
guard CommandLine.arguments.count == 2,
      let lib = dlopen(CommandLine.arguments[1], RTLD_NOW),
      let sym = dlsym(lib, "hao_sv_collect_value_patches"),
      let test = dlsym(lib, "hao_test_switches"), test.load(as: Bool.self) else {
    print("svfieldops requires a TEST_SWITCHES runtime"); exit(2)
}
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
let object = Item()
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
precondition(refused > 0 && patched > 0)
print("svfieldops: PASS calls=\(calls) refused=\(refused) patches=\(patched)")
