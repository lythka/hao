// Extended existentials (`any P<A>`, metadata kind 0x307: a protocol with a primary associated type,
// constrained) copied through native witnesses (tests/guest/svextexist.sh): Arrays and Optionals of them,
// built with layout-string value witnesses. Their containers are the plain existential's: the opaque one
// (three buffer words, the dynamic type at 24, a witness table) and the class-bound one (the object word,
// a table), with the same extra inhabitants (0, then k on arm64 and 2k on x86_64).
//   opaque: an inline value with a `C?` (nil and present) and with a `C??` (each case), a boxed one, a class;
//   bound:  a class-bound `any Q<Int>`;  nils: `(any P<Int>)?` and `??` nils.
import Darwin

final class C { let n: Int; init(_ n: Int) { self.n = n } }
protocol Model<Context> { associatedtype Context; var name: String { get } }
protocol Owner<Context>: AnyObject { associatedtype Context; var name: String { get } }
struct Small: Model { typealias Context = Int; var c: C?; var name: String { "small \(c?.n ?? -1)" } }
struct Pair: Model {
    typealias Context = Int; var o: C??
    var name: String { switch o { case .none: return "pair nil"; case .some(.none): return "pair some(nil)"; case .some(.some(let c)): return "pair \(c.n)" } }
}
struct Big: Model { typealias Context = Int; var a = 1, b = 2, c = 3, d = 4, e = 5; var name: String { "big \(a + b + c + d + e)" } }
final class Ref: Model, Owner { typealias Context = Int; let n: Int; init(_ n: Int) { self.n = n }; var name: String { "ref \(n)" } }

@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func copied<X>(_ v: X) -> X { let w = v; return w }

// Ordinary class-bound containers use a type-only owned result at witness/storage
// boundaries. Copies and a borrow must keep the object alive until the retained
// native array storage releases it; compare the actual lifetime with native ARM.
protocol PlainOwner: AnyObject { var number: Int { get } }
var plainDestroyed = 0
weak var plainObserved: PlainRef?
final class PlainRef: PlainOwner {
    let number = 9
    deinit { plainDestroyed += 1 }
}
@inline(never) func borrowed(_ value: borrowing any PlainOwner) -> Int { value.number }
@inline(never) func retainedOwners() -> [any PlainOwner] {
    let value = PlainRef()
    plainObserved = value
    return copied([value as any PlainOwner])
}
@inline(never) func ordinaryLifetime() {
    var held: [any PlainOwner]? = retainedOwners()
    precondition(plainObserved != nil && plainDestroyed == 0)
    print("ordinary borrowed", borrowed(held![0]), copied(held![0]).number)
    held = nil
    precondition(plainObserved == nil && plainDestroyed == 1)
    print("ordinary released", plainDestroyed)
}

@main struct Main {
    static func main() {
        setbuf(stdout, nil)
        ordinaryLifetime()
        let all: [any Model<Int>] = [Small(c: C(1)), Small(c: nil), Pair(o: .none), Pair(o: .some(nil)), Pair(o: C(2)),
                                     Big(), Ref(3)]
        print("opaque", copied(all).map(\.name))
        for m in all { print("opaque", copied(m).name, copied(Optional(m))?.name ?? "nil") }
        let owners: [any Owner<Int>] = [Ref(4), Ref(5)]
        print("bound", copied(owners).map(\.name), copied(Optional(owners[0]))?.name ?? "nil")
        let n1: (any Model<Int>)? = nil, n2: (any Model<Int>)?? = .some(nil), n3: (any Owner<Int>)?? = nil
        print("nils", copied(n1) == nil, copied(n2).map { $0 == nil } ?? false, copied(n3) == nil)
    }
}
