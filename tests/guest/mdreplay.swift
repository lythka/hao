// Swift metadata recorded and replayed (tests/guest/mdreplay.sh): SwiftUI views over guest types, built through
// generic code: generic structs, parameter packs (TupleContent), resilient types, run-time witness tables.
// Each shape is copied and destroyed N times through unspecialized generic code; prints each shape's size.
//   mdreplay [N] [SHAPE]
import SwiftUI
import Combine
import Foundation

final class Model: ObservableObject { @Published var on = false; var name: String? = "Wi-Fi" }
struct Tile: View {
    var title: String
    var subtitle: String?
    var icon: Image?
    var action: () -> Void
    var model: Model?
    var tint: Color?
    var expanded: Bool
    var body: some View { Text(title) }
}
enum Glyph { case symbol(String), image(Image), none }
/* a guest struct of resilient native fields: its metadata is laid out at run time, once (singleton initialization) */
struct Styled { var font: Font; var color: Color; var title: String }
struct Toggle2<Label: View>: View {
    var label: Label
    var glyph: Glyph
    var on: Binding<Bool>?
    var onChange: ((Bool) -> Void)?
    var body: some View { label }
}

let n = CommandLine.arguments.count > 1 ? Int(CommandLine.arguments[1]) ?? 20000 : 20000
let only = CommandLine.arguments.count > 2 ? CommandLine.arguments[2] : nil
var sink = 0
@inline(never) func touch(_ p: UnsafeMutableRawPointer) { sink &+= Int(bitPattern: p) & 1 }
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func churn<T>(_ v: T, _ n: Int) {
    for _ in 0..<n { var c = v; withUnsafeMutablePointer(to: &c) { touch(UnsafeMutableRawPointer($0)) } }
}
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func bench<T>(_ name: String, _ v: T) {
    if let only = only, only != name { return }
    churn(v, 200)
    let t0 = DispatchTime.now().uptimeNanoseconds
    churn(v, n)
    let t1 = DispatchTime.now().uptimeNanoseconds
    print(name.padding(toLength: 12, withPad: " ", startingAt: 0), "size", MemoryLayout<T>.size, "ns=" + String(Int(Double(t1 - t0) / Double(n))))
}
let model = Model()
let subject = PassthroughSubject<Void, Never>()
@MainActor func shapes() {
    let tile = Tile(title: "Wi-Fi", subtitle: nil, icon: Image(systemName: "wifi"), action: { sink += 1 }, model: model,
                    tint: nil, expanded: false)
    bench("tile", tile)
    bench("padded", tile.padding(4))
    let wrapped = tile.contextMenu { ZStack { Text("a"); Image(systemName: "x") } }
                      .onReceive(subject) { sink += 1 }
                      .padding(4).background(Color.red).focusable().id(3)
    bench("wrapped", wrapped)
    let toggle = Toggle2(label: wrapped, glyph: .symbol("wifi"), on: nil, onChange: nil)
    bench("toggle", toggle.padding(2).opacity(0.5))
    bench("optional", Optional(wrapped))
    bench("conditional", Bool.random() ? AnyView(wrapped) : AnyView(Text("x")))
    bench("styled", Optional(Styled(font: .body, color: .blue, title: "s")))
    bench("styledpair", (Styled(font: .caption, color: .red, title: "p"), wrapped))
    bench("existential", Optional<any View & Sendable>.none)   /* an existential the runtime builds, as an argument */
}
MainActor.assumeIsolated { shapes() }
if sink == 12345 { print(sink) }
