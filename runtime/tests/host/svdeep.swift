import Foundation
// hao's Swift value walk (src/bridge/swift/swiftvalue/Recipe.c hao_sv_collect_value_patches, as at a guest call of a
// native witness) over native x86_64 tuples nested D deep, ((((C??, Int), Int) ...), built at run time by
// generic recursion, holding an outer nil (tests/host/svdeep.sh). Prints per depth whether the walk certified
// the value (its patch count) and the cost of its first walk and the mean of N more, in microseconds.
final class C { let n: Int; init(_ n: Int) { self.n = n } }

typealias Values = @convention(c) (UnsafeRawPointer, UnsafeRawPointer, UnsafeMutableRawPointer, UInt32,
                                   UnsafeMutablePointer<UnsafeRawPointer?>, Int32, UnsafeRawPointer?,
                                   UnsafeMutablePointer<UInt32>) -> Int32
guard let lib = dlopen(CommandLine.arguments[1], RTLD_NOW), let sym = dlsym(lib, "hao_sv_collect_value_patches") else {
    print("no libhao walker"); exit(2)
}
let values = unsafeBitCast(sym, to: Values.self)
let patches = UnsafeMutableRawPointer.allocate(byteCount: 64 * 40, alignment: 8)   // empty_patch: 40 bytes
let repeats = CommandLine.arguments.count > 2 ? Int(CommandLine.arguments[2]) ?? 1000 : 1000

func walk<T>(_ v: inout T) -> Int32 {
    var unresolved: UnsafeRawPointer? = nil
    var passes: UInt32 = 0
    let type = unsafeBitCast(T.self as Any.Type, to: UnsafeRawPointer.self)
    return withUnsafePointer(to: &v) { values(type, UnsafeRawPointer($0), patches, 64, &unresolved, 1, nil, &passes) }
}
func now() -> UInt64 { DispatchTime.now().uptimeNanoseconds }
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func nest<T>(_ v: T, _ depth: Int, _ left: Int) {
    if left > 0 { nest((v, left), depth, left - 1); return }
    var value = v
    let t0 = now()
    let first = walk(&value)
    let t1 = now()
    for _ in 0..<repeats { _ = walk(&value) }
    let t2 = now()
    print("depth \(depth)", first >= 0 ? "walk \(first)" : "refused",
          String(format: "first %.1f us repeat %.2f us", Double(t1 - t0) / 1000, Double(t2 - t1) / 1000 / Double(repeats)))
}
for depth in [1, 16, 40, 100, 300] { nest(C??.none, depth, depth) }
