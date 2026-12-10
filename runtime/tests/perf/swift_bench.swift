// Per-value cost of hao's Swift boundary, one shape at a time (tests/perf/run.sh). Generic code the
// optimizer does not specialize copies values through libswiftCore's native witnesses (Optional, tuple),
// where hao's value walk runs; the other shapes are ordinary native Swift calls with values (Dictionary,
// Array, String). stdout is a checksum of every result (compared with native arm64); stderr has one
// "swift SHAPE ns=..." line per shape, per operation.
//   swift_bench [N] [SHAPE]
import Foundation
import SwiftUI

final class C { let n: Int; init(_ n: Int) { self.n = n } }
struct G { var n: Int; var c: C? }
struct K { var a: Int; var b: String }
enum E { case a(Int), b(C), c }
final class Box { let f: (Int) -> Int; init(_ f: @escaping (Int) -> Int) { self.f = f } }

@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func copied<T>(_ v: T) -> T { let w = v; return w }

// a lazy sequence behind an existential: native libswiftCore witnesses call the guest's closure per element
@inline(never) func erased<S: Sequence<Int>>(_ s: S) -> any Sequence<Int> { s }
@inline(never) func total(_ s: any Sequence<Int>) -> Int { var a = 0; for x in s { a &+= x }; return a }
struct Key: CodingKey {
    var stringValue: String
    var intValue: Int? { nil }
    init?(stringValue: String) { self.stringValue = stringValue }
    init?(intValue: Int) { nil }
}
struct Rec: Codable { var someKey: Int; var otherKey: Int }

@inline(never) func opt(_ i: Int) -> C?? { i % 3 == 0 ? .none : i % 3 == 1 ? .some(nil) : .some(.some(C(i))) }

func ns(_ t0: UInt64, _ t1: UInt64, _ n: Int) -> String { String(format: "%.1f", Double(t1 - t0) / Double(n)) }

@main struct Main {
    static func main() {
        let args = CommandLine.arguments
        let n = args.count > 1 ? Int(args[1]) ?? 20000 : 20000
        let only = args.count > 2 ? args[2] : nil
        func shape(_ name: String, _ body: () -> Int) {
            if let only = only, only != name { return }
            let t0 = DispatchTime.now().uptimeNanoseconds
            let acc = body()
            let t1 = DispatchTime.now().uptimeNanoseconds
            print(name, acc)
            FileHandle.standardError.write("swift \(name.padding(toLength: 12, withPad: " ", startingAt: 0)) ns=\(ns(t0, t1, n))\n".data(using: .utf8)!)
        }
        // C?? through Optional's native witnesses
        shape("optcopy") { var acc = 0; for i in 0..<n { if case .some(.some(let c)) = copied(opt(i)) { acc += c.n } else { acc += 1 } }; return acc }
        // a tuple with a nil beside an Int, through the native tuple witnesses
        shape("tuplecopy") { var acc = 0; for i in 0..<n { let t = copied((opt(i), i)); acc += t.1 + (t.0 == nil ? 1 : 0) }; return acc }
        // a tuple holding a guest struct and a guest enum
        shape("guesttuple") {
            var acc = 0
            for i in 0..<n {
                let e: E = i % 3 == 0 ? .a(i) : i % 3 == 1 ? .b(C(i)) : .c
                let t = copied((G(n: i, c: nil), e, opt(i)))
                if case .a(let k) = t.1 { acc += k } else { acc += t.0.n }
            }
            return acc
        }
        // Dictionary<String, Int?> lookups
        shape("dict") {
            var d: [String: Int?] = [:]
            for k in 0..<64 { d["key\(k)"] = k % 2 == 0 ? k : nil }
            var acc = 0
            for i in 0..<n { if let v = d["key\(i & 63)"] { acc += v ?? 1 } }
            return acc
        }
        // [Int?] append and read
        shape("array") {
            var a: [Int?] = []
            a.reserveCapacity(64)
            var acc = 0
            for i in 0..<n { if a.count == 64 { a.removeAll(keepingCapacity: true) }; a.append(i % 5 == 0 ? nil : i); acc += a.last!.map { $0 & 7 } ?? 1 }
            return acc
        }
        // SwiftUI property wrappers read outside a view: native generic getters returning A
        shape("state") { let s = State(initialValue: 3); var acc = 0; for i in 0..<n { acc += s.wrappedValue + (i & 1) }; return acc }
        shape("binding") { let b = Binding.constant(5); var acc = 0; for i in 0..<n { acc += b.wrappedValue + (i & 1) }; return acc }
        // a key path literal evaluated and applied
        shape("keypath") { let k = K(a: 2, b: "x"); var acc = 0; for i in 0..<n { let p = (i & 1) == 0 ? \K.a : \K.b.count; acc += k[keyPath: p] }; return acc }
        // a native View modifier on a guest-built view (no rendering)
        shape("modifier") { var acc = 0; for i in 0..<n { let v = Text("v").padding(CGFloat(i & 3)); acc += MemoryLayout.size(ofValue: v) & 1 + 1 }; return acc }
        // Swift closures guest code made, called by native code (src/translate/jit.c closure_value): per element of a
        // lazy map behind an existential, per key of a JSON decode with a custom key strategy
        shape("lazyclosure") { total(erased((0..<n).lazy.map { $0 & 7 })) }
        shape("jsonclosure") {
            let d = JSONDecoder()
            d.keyDecodingStrategy = .custom { keys in Key(stringValue: keys.last!.stringValue == "a" ? "someKey" : "otherKey")! }
            let data = Data(#"{"a": 1, "b": 2}"#.utf8)
            var acc = 0
            for _ in 0..<n / 16 { acc &+= (try! d.decode(Rec.self, from: data)).otherKey }
            return acc
        }
        // the same closures called by guest code through their entries
        shape("guestclosure") {
            let fs: [(Int) -> Int] = [{ $0 &+ 1 }, { $0 &* 3 }, { $0 ^ 5 }]
            var acc = 0
            for i in 0..<n { acc &+= fs[i % 3](i) }
            return acc
        }
        // a guest object holding a closure, retained and released by the native runtime (both see it as an argument)
        shape("boxretain") {
            let b = Box { $0 + 1 }
            var acc = 0
            for i in 0..<n { let u = Unmanaged.passUnretained(b).retain(); acc += u.takeUnretainedValue().f(i & 1); u.release() }
            return acc
        }
        // String interpolation and comparison
        shape("string") { var acc = 0; for i in 0..<n { let s = "v\(i & 255)-\(i % 7)"; acc += s.utf8.count + (s < "v5" ? 1 : 0) }; return acc }
    }
}
