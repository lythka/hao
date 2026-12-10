import Foundation
import SwiftUI
// Per-value cost of hao's Swift value walk (src/bridge/swift/swiftvalue/Recipe.c hao_sv_collect_value_patches, as at a
// guest call of a native witness) in a host x86_64 process, over native values of the shapes UI processes
// pass: Optionals of classes, tuples, multi-payload enums (fixed and runtime-laid), String-carrying enums,
// SwiftUI's Text, Font and Color. Prints per shape the walk's verdict (patch count, or refused) and the mean
// of N walks in nanoseconds (tests/perf/run.sh). The verdicts are informational; the cost is the point.
//   svbench LIBHAO [N] [SHAPE]
final class C { let n: Int; init(_ n: Int) { self.n = n } }
enum Multi { case a(Int), b(C), c(String), d }
enum Generic<T> { case some(T), pair(T, T), none }
enum Named { case title(String), empty, other }
enum Tagged { case small(Int8), word(Int), none }   // 9 bytes: no spare bits, an extra tag byte

typealias Values = @convention(c) (UnsafeRawPointer, UnsafeRawPointer, UnsafeMutableRawPointer, UInt32,
                                   UnsafeMutablePointer<UnsafeRawPointer?>, Int32, UnsafeRawPointer?,
                                   UnsafeMutablePointer<UInt32>) -> Int32
guard let lib = dlopen(CommandLine.arguments[1], RTLD_NOW), let sym = dlsym(lib, "hao_sv_collect_value_patches") else {
    print("no libhao walker"); exit(2)
}
let values = unsafeBitCast(sym, to: Values.self)
let patches = UnsafeMutableRawPointer.allocate(byteCount: 64 * 40, alignment: 8)   // empty_patch: 40 bytes
let repeats = CommandLine.arguments.count > 2 ? Int(CommandLine.arguments[2]) ?? 20000 : 20000
let only = CommandLine.arguments.count > 3 ? CommandLine.arguments[3] : nil

@inline(never) func walk<T>(_ v: inout T) -> Int32 {
    var unresolved: UnsafeRawPointer? = nil
    var passes: UInt32 = 0
    let type = unsafeBitCast(T.self as Any.Type, to: UnsafeRawPointer.self)
    return withUnsafePointer(to: &v) { values(type, UnsafeRawPointer($0), patches, 64, &unresolved, 1, nil, &passes) }
}
func now() -> UInt64 { DispatchTime.now().uptimeNanoseconds }
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func bench<T>(_ name: String, _ v: T) {
    if let only = only, only != name { return }
    var value = v
    let first = walk(&value)
    let t0 = now()
    for _ in 0..<repeats { _ = walk(&value) }
    let t1 = now()
    print(name.padding(toLength: 14, withPad: " ", startingAt: 0), first >= 0 ? "walk \(first)" : "refused",
          String(format: "ns=%.0f", Double(t1 - t0) / Double(repeats)))
}
bench("optclass", C?.none)
bench("optopt", C??.some(nil))
bench("tuple", (C??.none, 1))
bench("multi", Multi.c("x"))
bench("multinil", Multi?.none)
bench("generic", Generic<C?>.pair(nil, C(1)))
bench("tagged", Tagged?.some(.word(3)))
bench("taggednil", Tagged?.none)
bench("named", Named.title("t"))
bench("namedopt", Named?.none)
bench("string", "a string long enough to be heap allocated" as String?)
bench("array", [C?.none, C(2)] as [C?]?)
bench("text", Text("hello"))
bench("textopt", Text?.none)
bench("font", Font.body.weight(.bold) as Font?)
bench("color", Color.red as Color?)
bench("edges", EdgeInsets(top: 1, leading: 2, bottom: 3, trailing: 4) as EdgeInsets?)
bench("alignment", Alignment.center as Alignment?)
bench("anyview", AnyView(Text("x")) as AnyView?)
// Larger values of the kinds a SwiftUI process's commit handlers copy and destroy through native witnesses
// (MenuBarAgent, 2026-12-02: most of its main thread's hao time): a modifier chain of views, and a record of
// many optional references, enums and collections.
struct Record {
    var a: C?, b: C?, c: C?, d: C??, e: Multi?, f: Int, g: String?, h: [Int]?, j: Tagged?
    var k: (C?, Int, C?), l: Font?, m: Color?, n: Text?, o: AnyHashable?, p: Generic<C?>?
}
let record = Record(a: C(1), b: nil, c: C(3), d: .some(nil), e: .b(C(4)), f: 5, g: "g", h: [1],
                    j: .word(1), k: (nil, 2, C(5)), l: .body, m: .red, n: Text("n"), o: AnyHashable(7), p: .pair(nil, C(1)))
bench("record", record)
bench("recordopt", record as Record?)
@MainActor func views() -> some View {
    VStack(alignment: .leading, spacing: 4) {
        Text("Title").font(.headline).foregroundColor(.primary)
        HStack { Image(systemName: "wifi"); Text("Wi-Fi").padding(.horizontal, 6); Spacer(); Toggle("", isOn: .constant(true)) }
            .padding(8).background(Color.gray.opacity(0.2)).cornerRadius(8)
        Text("Detail").font(.caption).opacity(0.7).frame(maxWidth: .infinity, alignment: .leading)
    }.padding()
}
bench("viewtree", MainActor.assumeIsolated { views() })
bench("anyhashable", AnyHashable("key") as AnyHashable?)
bench("dictionary", ["a": C(1), "b": nil] as [String: C?]?)
