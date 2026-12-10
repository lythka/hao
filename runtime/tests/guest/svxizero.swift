// Native single-payload enums whose one empty case is the payload's first extra inhabitant, a pointer word's
// XI0 (tests/guest/svxizero.sh): SwiftUI's ForEach holds such an enum (its id generator: a key path or the
// offset, size 8, one empty case), instantiated over guest types by the native runtime. Generic code the
// optimizer does not specialize copies ForEach values, Optionals and Arrays of them through native
// witnesses, which walk the enum: its empty case is the word 0 on both architectures.
//   ident: ForEach over Identifiable elements;  path: ForEach(_, id: key path);  range: ForEach(0..<n).
import SwiftUI

struct Item: Identifiable { let id: Int; let name: String }

@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func copied<X>(_ v: X) -> X { let w = v; return w }

@main struct Main {
    static func main() {
        setbuf(stdout, nil)
        let items = [Item(id: 1, name: "a"), Item(id: 2, name: "b")]
        let ident = ForEach(items) { Text($0.name) }
        let path = ForEach(items, id: \.name) { Text($0.name) }
        let range = ForEach(0..<3) { Text("\($0)") }
        print("ident", copied(ident).data.map(\.name), copied(Optional(ident))?.data.count ?? -1)
        print("path", copied(path).data.map(\.id), copied(Optional(path))?.data.count ?? -1, copied([path, path]).count)
        print("range", Array(copied(range).data), copied(Optional(range))?.data.count ?? -1, copied([range]).map { $0.data.count })
        print("nil", copied(Optional<ForEach<[Item], Int, Text>>.none) == nil)
    }
}
