// Swift runtime calls through import stubs (tests/guest/fusedstub.sh): swift_retain/swift_release and
// swift_bridgeObjectRelease (the raw route) from the same call sites many times, releases whose deinit
// runs guest code, uniqueness checks that pass and fail, swift_release's slot rebound to a guest hook
// and back, and a Swift error thrown by a guest closure through a native stdlib generic. Output must
// equal native arm64 under hao's JIT, interpreter and AOT.

@_silgen_name("fused_rebind") func fused_rebind(_ name: UnsafePointer<CChar>, _ to: UnsafeRawPointer?) -> UnsafeRawPointer?
@_silgen_name("fused_hook_install") func fused_hook_install() -> Int32
@_silgen_name("fused_hook_remove") func fused_hook_remove()
@_silgen_name("fused_hook_calls") func fused_hook_calls() -> Int

var deinits = 0
final class Obj {
    let id: Int
    var next: Obj?
    init(_ i: Int) { id = i }
    deinit { deinits += 1 }
}

@inline(never) func churn(_ o: Obj, _ n: Int) -> Int {
    var s = 0
    for _ in 0..<n {
        let u = Unmanaged.passUnretained(o).retain()
        s &+= u.takeUnretainedValue().id
        u.release()
    }
    return s
}

@inline(never) func makeAndDrop(_ n: Int) {
    for k in 0..<n {
        let a = Obj(k)
        a.next = Obj(k + 1)          // released by a's deinit: guest code inside the native release
        withExtendedLifetime(a) {}
    }
}

@inline(never) func uniqueness() -> (Bool, Bool) {
    var a = Obj(1)
    let first = isKnownUniquelyReferenced(&a)
    let b = a
    let second = isKnownUniquelyReferenced(&a)
    withExtendedLifetime(b) {}
    return (first, second)
}

@inline(never) func strings(_ n: Int) -> Int {
    var total = 0
    for k in 0..<n {
        let s = "item \(k) of \(n)"   // bridgeObject retains and releases
        total &+= s.utf8.count
    }
    return total
}

struct Odd: Error { let value: Int }

@inline(never) func throwing(_ xs: [Int]) -> String {
    do {
        let r = try xs.map { x -> Int in
            if x % 2 == 1 { throw Odd(value: x) }
            return x * 10
        }
        return "mapped \(r)"
    } catch let e as Odd {
        return "caught odd \(e.value)"
    } catch {
        return "caught other"
    }
}

let o = Obj(3)
print("1 churn", churn(o, 200_000), "deinits", deinits)
makeAndDrop(1000)
print("2 deinits", deinits)
let (u1, u2) = uniqueness()
print("3 unique", u1, u2, "deinits", deinits)
print("4 strings", strings(20_000))
print("5 hook", fused_hook_install())
makeAndDrop(100)
print("5 churn", churn(o, 1000), "deinits", deinits, "hooked", fused_hook_calls() > 0)
fused_hook_remove()
let before = fused_hook_calls()
makeAndDrop(100)
print("5 restored", churn(o, 1000), "deinits", deinits, "hook calls after", fused_hook_calls() - before)
print("6", throwing([2, 4, 6]))
print("6", throwing([2, 3, 6]))
var errs = 0
for k in 0..<500 { if throwing([0, 2, k]).hasPrefix("caught") { errs += 1 } }
print("6 caught", errs)
print("done", deinits)
