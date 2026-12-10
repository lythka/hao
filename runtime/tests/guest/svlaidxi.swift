// Guest single-payload enums whose empty cases are the extra inhabitants of a native resilient struct
// (tests/guest/svlaidxi.sh). Built with layout-string value witnesses: the enum's tag witnesses are the
// runtime's (SinglePayloadEnumGeneric) and its payload is a struct the runtime lays out from its fields'
// metadata, whose most-inhabited field is Foundation's PersonNameComponents (resilient: its native witnesses
// write its nils, x86_64's encoding under hao). Generic code the optimizer does not specialize copies each
// value through the runtime's witnesses of a generic struct holding it.
//   laid:  Entry, payload Item {Int, PersonNameComponents, String}: the empty cases are the native struct's
//          inhabitants, at the struct's pointer word;
//   fixed: Mark, payload Plain {Int, C, String}: a layout the compiler fixed, inhabitants arm64's, inline.
import Foundation

final class C { let n: Int; init(_ n: Int) { self.n = n } }
struct Item { var n: Int; var name: PersonNameComponents; var text: String }
enum Entry { case item(Item), first, second }
struct Plain { var n: Int; var c: C; var text: String }
enum Mark { case plain(Plain), first, second }
struct Box<T> { var a = 1, b = 2, c = 3; var element: T }

@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func copied<X>(_ v: X) -> X { let w = v; return w }

func person(_ s: String) -> PersonNameComponents { var p = PersonNameComponents(); p.givenName = s; return p }
func shown(_ e: Entry) -> String {
    switch e { case .item(let i): return "item(\(i.n) \(i.name.givenName ?? "-") \(i.text))"
    case .first: return "first"; case .second: return "second" }
}
func shown(_ m: Mark) -> String {
    switch m { case .plain(let p): return "plain(\(p.n) \(p.c.n) \(p.text))"; case .first: return "first"; case .second: return "second" }
}

@main struct Main {
    static func main() {
        setbuf(stdout, nil)
        let entries: [Entry] = [.item(Item(n: 1, name: person("a"), text: "t")), .first, .second]
        for e in entries {
            let b = copied(Box(element: e))
            print("laid", shown(b.element), copied(Optional(e)).map(shown) ?? "nil", b.a + b.b + b.c)
        }
        print("laid", copied(entries).map(shown), copied(Entry?.none).map(shown) ?? "nil")
        let marks: [Mark] = [.plain(Plain(n: 2, c: C(3), text: "u")), .first, .second]
        for m in marks {
            let b = copied(Box(element: m))
            print("fixed", shown(b.element), copied(Optional(m)).map(shown) ?? "nil")
        }
        print("fixed", copied(marks).map(shown))
    }
}
