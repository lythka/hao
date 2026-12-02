// Native Swift code calling Swift function values that guest code made (jit.c closure_value): closures left in a
// generic value that native witnesses call (lazy sequences behind an existential), in a resilient enum payload
// (Foundation's JSON coding strategies), with a context, a floating-point or indirect result, a thrown error, and
// called by guest code too. Under hao each native call must enter the guest closure through its Swift entry, not
// the NX-fault path (tests/guest/closureentry.sh checks the output against native arm64 and the fault count).
//   closureentry [N]
import Foundation

struct Big: Equatable { var a: Int, b: Int, c: Int, d: Int, e: Int }
struct Item: Codable { var someKey: Int; var otherKey: String; var when: Date; var blob: Data }
struct AnyKey: CodingKey {
    var stringValue: String
    var intValue: Int? { nil }
    init(_ s: String) { stringValue = s }
    init?(stringValue: String) { self.stringValue = stringValue }
    init?(intValue: Int) { nil }
}
struct Odd: Error { var at: Double }
final class Counter { var n = 0 }

// the existential keeps the optimizer from specializing: native libswiftCore witnesses iterate
@inline(never) func erase<S: Sequence>(_ s: S) -> any Sequence<S.Element> { s }
@inline(never) func sum(_ s: any Sequence<Int>) -> Int { var a = 0; for x in s { a &+= x }; return a }
@inline(never) func fsum(_ s: any Sequence<Double>) -> Double { var a = 0.0; for x in s { a += x }; return a }
@inline(never) func bsum(_ s: any Sequence<Big>) -> Int { var a = 0; for x in s { a &+= x.a &+ x.b &* 3 &+ x.e }; return a }
@inline(never) func count<T>(_ s: any Sequence<T>) -> Int { var k = 0; for _ in s { k += 1 }; return k }

@main struct Main {
    static func main() {
        let n = CommandLine.arguments.count > 1 ? Int(CommandLine.arguments[1]) ?? 200 : 200
        // generic values: thin closures, a captured context, a float result, an indirect (5-word) result
        print("lazymap", sum(erase((0..<n).lazy.map { $0 &* 3 })))
        print("lazyfilter", sum(erase((0..<n).lazy.filter { $0 & 1 == 0 })))
        print("compactmap", sum(erase((0..<n).lazy.compactMap { $0 % 3 == 0 ? nil : $0 })))
        print("unfold", sum(erase(sequence(first: 0) { $0 + 1 < n ? $0 + 1 : nil })))
        print("unfoldstate", sum(erase(sequence(state: 0) { (s: inout Int) -> Int? in s += 1; return s <= n ? s : nil })))
        let k = Int(CommandLine.arguments.count) + 6
        let c = Counter()
        print("captured", sum(erase((0..<n).lazy.map { c.n += 1; return $0 &* k })), c.n)
        print("double", fsum(erase((0..<n).lazy.map { Double($0) * 0.5 + 0.25 })))
        print("big", bsum(erase((0..<n).lazy.map { Big(a: $0, b: $0 &* 2, c: 3, d: 4, e: $0 & 5) })))
        print("chained", sum(erase((0..<n).lazy.filter { $0 % 5 != 0 }.map { $0 &+ k }.filter { $0 & 3 != 0 })))
        print("nested", count(erase((0..<n / 10).lazy.map { i in erase((0..<i).lazy.map { $0 &* i }) })))

        // native calls of the same values from several threads at once (the first ones while the entries are made)
        var parts = [Int](repeating: 0, count: 8)
        parts.withUnsafeMutableBufferPointer { p in
            DispatchQueue.concurrentPerform(iterations: 8) { t in
                p[t] = sum(erase((0..<n).lazy.map { $0 &* (t + 1) })) &+ sum(erase((0..<n).lazy.filter { $0 % (t + 2) == 0 }))
            }
        }
        print("threads", parts)

        // resilient enum payloads: Foundation's coding strategies
        let dec = JSONDecoder()
        dec.keyDecodingStrategy = .custom { keys in AnyKey(keys.last!.stringValue.replacingOccurrences(of: "_", with: "")) }
        dec.dateDecodingStrategy = .custom { d in
            let v = try d.singleValueContainer().decode(Double.self)
            if v.truncatingRemainder(dividingBy: 7) == 3 { throw Odd(at: v) }
            return Date(timeIntervalSince1970: v)
        }
        dec.dataDecodingStrategy = .custom { d in Data(try d.singleValueContainer().decode(String.self).utf8.reversed()) }
        var acc = 0, thrown = 0
        for i in 0..<n {
            let json = #"{"some_Key": \#(i), "other_Key": "v\#(i)", "when": \#(i), "blob": "ab\#(i % 10)"}"#
            do {
                let item = try dec.decode(Item.self, from: Data(json.utf8))
                acc &+= item.someKey &+ item.otherKey.count &+ Int(item.when.timeIntervalSince1970) &+ Int(item.blob.first ?? 0)
            } catch let e as Odd { thrown += 1; acc &+= Int(e.at) } catch { print("unexpected", error) }
        }
        print("decode", acc, thrown)
        let enc = JSONEncoder()
        enc.outputFormatting = .sortedKeys
        enc.keyEncodingStrategy = .custom { keys in AnyKey(keys.last!.stringValue.uppercased()) }
        enc.dateEncodingStrategy = .custom { d, e in var s = e.singleValueContainer(); try s.encode(d.timeIntervalSince1970 * 2) }
        enc.dataEncodingStrategy = .custom { d, e in var s = e.singleValueContainer(); try s.encode(d.count) }
        var bytes = 0, sample = ""
        for i in 0..<n {
            let out = try! enc.encode(Item(someKey: i, otherKey: "w", when: Date(timeIntervalSince1970: Double(i)), blob: Data(count: i % 4)))
            bytes += out.count
            if i == 3 { sample = String(decoding: out, as: UTF8.self) }
        }
        print("encode", bytes, sample)

        // the same closures called by guest code, before and after native code called them
        let fs: [(Int) -> Int] = [{ $0 &+ 1 }, { $0 &* k }, { c.n += $0; return c.n }]
        var g = 0
        for i in 0..<n { g &+= fs[i % 3](i) }
        print("guest", g, sum(erase((0..<n).lazy.map(fs[1]))), fs.map { $0(7) })
    }
}
