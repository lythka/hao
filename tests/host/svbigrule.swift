// hao's Swift value walk (hao_sv_collect_value_patches, as at a guest call of a native witness) over
// native x86_64 values past the rules' old bounds (tests/host/svbigrule.sh): Optionals and a runtime-laid
// multi-payload enum over 4096 bytes, an Optional nil whose inhabitants lie 1 to 100 tuple levels down (the
// XI search), and an Optional whose inhabitants are a Bool's byte as deep (the byte-XI search). Prints per
// value whether the walk certified it (its patch count) or refused it.
import Foundation
final class C { let n: Int; init(_ n: Int) { self.n = n } }
typealias Values = @convention(c) (UnsafeRawPointer, UnsafeRawPointer, UnsafeMutableRawPointer, UInt32,
                                   UnsafeMutablePointer<UnsafeRawPointer?>, Int32, UnsafeRawPointer?,
                                   UnsafeMutablePointer<UInt32>) -> Int32
guard let lib = dlopen(CommandLine.arguments[1], RTLD_NOW), let sym = dlsym(lib, "hao_sv_collect_value_patches") else {
    print("no libhao walker"); exit(2)
}
let values = unsafeBitCast(sym, to: Values.self)
let patches = UnsafeMutableRawPointer.allocate(byteCount: 64 * 40, alignment: 8)
func walk<T>(_ label: String, _ v: T, _ existentials: Int32 = 1) {
    var value = v
    var unresolved: UnsafeRawPointer? = nil
    var passes: UInt32 = 0
    let type = unsafeBitCast(T.self as Any.Type, to: UnsafeRawPointer.self)
    let n = withUnsafePointer(to: &value) { values(type, UnsafeRawPointer($0), patches, 64, &unresolved, existentials, nil, &passes) }
    print(label, "size", MemoryLayout<T>.size, n >= 0 ? "walk \(n)" : "refused")
}
typealias I8 = (Int, Int, Int, Int, Int, Int, Int, Int)
typealias I64 = (I8, I8, I8, I8, I8, I8, I8, I8)
typealias I512 = (I64, I64, I64, I64, I64, I64, I64, I64)
let z8: I8 = (0, 0, 0, 0, 0, 0, 0, 0)
let z64: I64 = (z8, z8, z8, z8, z8, z8, z8, z8)
let z512: I512 = (z64, z64, z64, z64, z64, z64, z64, z64)
enum Two<A, B> { case a(A), b(B) }
struct Big { var c: C; var pad: I512 }
walk("big?? nil", Optional<Optional<Big>>.none)
walk("big?? some(nil)", Optional<Optional<Big>>.some(.none))
walk("two.a(nil,pad)", Two<(C??, I512), Int>.a((nil, z512)))
walk("two.b", Two<(C??, I512), Int>.b(3))
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func nest<T>(_ v: T, _ depth: Int, _ left: Int) {
    if left > 0 { nest((v, left), depth, left - 1); return }
    walk("deep \(depth) nil", Optional<Optional<T>>.none)
    walk("deep \(depth) some(nil)", Optional<Optional<T>>.some(.none))
}
for d in [1, 16, 40, 100] { nest(C(1), d, d) }
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func nestb<T>(_ v: T, _ depth: Int, _ left: Int) {
    if left > 0 { nestb((v, left), depth, left - 1); return }
    walk("bytes \(depth) nil", Optional<T>.none)
    walk("bytes \(depth) some", Optional<T>.some(v))
}
for d in [1, 16, 40, 100] { nestb(true, d, d) }
