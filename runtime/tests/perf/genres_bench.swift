// Per-call cost of guest calls of native generic module-level functions whose results hao converts
// (src/bridge/swift/swiftcc.c genres): T with T = C?? and T? with T = C?, from tests/perf/genres_lib.swift.
// stdout is a checksum (compared with native arm64); stderr has one "gen SHAPE ns=..." line per shape.
//   genres_bench [N]
import Foundation
import GRLib

final class C { let n: Int; init(_ n: Int) { self.n = n } }
@inline(never) func opt(_ i: Int) -> C?? { i % 3 == 0 ? .none : i % 3 == 1 ? .some(nil) : .some(.some(C(i))) }
@inline(never) func count(_ v: C??) -> Int { switch v { case .none: return 1; case .some(.none): return 2; case .some(.some(let c)): return c.n & 7 } }

@main struct Main {
    static func main() {
        let n = CommandLine.arguments.count > 1 ? Int(CommandLine.arguments[1]) ?? 20000 : 20000
        func shape(_ name: String, _ body: () -> Int) {
            let t0 = DispatchTime.now().uptimeNanoseconds
            let acc = body()
            let t1 = DispatchTime.now().uptimeNanoseconds
            print(name, acc)
            FileHandle.standardError.write("gen \(name.padding(toLength: 12, withPad: " ", startingAt: 0)) ns=\(String(format: "%.1f", Double(t1 - t0) / Double(n)))\n".data(using: .utf8)!)
        }
        shape("same") { var acc = 0; for i in 0..<n { acc += count(same(opt(i))) }; return acc }
        shape("optional") { var acc = 0; for _ in 0..<n { acc += emptyOne(C?.self) == nil ? 1 : 0 }; return acc }
    }
}
