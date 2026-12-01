// C records whose fields Swift reflection does not report (tests/guest/svcunion.sh): in6_addr holds an
// imported C union, so the value walk found no fields to certify inside it. Generic code the optimizer does
// not specialize copies tuples through libswiftCore's native tuple witnesses; each tuple holds a `C??` whose
// outer nil guest code writes as arm64's 1 (x86_64's is 2) beside one of:
//   addr:  in6_addr;
//   sock:  sockaddr_in6 (an in6_addr inside a C struct);
//   inet:  a guest struct holding an in6_addr and a String.
import Darwin

final class C { let n: Int; init(_ n: Int) { self.n = n } }
struct Inet { var addr: in6_addr; var name: String }

@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func copied<X>(_ v: X) -> X { let w = v; return w }

func shownC(_ v: C??) -> String {
    switch v { case .none: return "nil"; case .some(.none): return "some(nil)"; case .some(.some(let c)): return "some(\(c.n))" }
}
func bytes(_ a: in6_addr) -> String { withUnsafeBytes(of: a) { $0.map { String($0) }.joined(separator: ".") } }
func addr(_ k: UInt8) -> in6_addr {
    var a = in6_addr()
    withUnsafeMutableBytes(of: &a) { for i in 0..<16 { $0[i] = UInt8(i) &* k } }
    return a
}

@main struct Main {
    static func main() {
        setbuf(stdout, nil)
        let cs: [C??] = [.none, .some(nil), .some(.some(C(3)))]
        for c in cs {
            let a = copied((c, addr(3)))
            print("addr", shownC(a.0), bytes(a.1))
            var s = sockaddr_in6(); s.sin6_port = 443; s.sin6_addr = addr(5); s.sin6_scope_id = 7
            let b = copied((c, s))
            print("sock", shownC(b.0), b.1.sin6_port, bytes(b.1.sin6_addr), b.1.sin6_scope_id)
            let i = copied((c, Inet(addr: addr(7), name: "n")))
            print("inet", shownC(i.0), bytes(i.1.addr), i.1.name)
        }
    }
}
