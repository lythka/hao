import Foundation

final class Item {}
enum Choice<T> { case value(T), text(String) }
struct Wrapped<T> { var value: T }
typealias Settle = @convention(c) (UnsafeRawPointer, UnsafeMutablePointer<Int32>) -> Int32
typealias Prepare = @convention(c) (UnsafeRawPointer) -> Int32
let lib = dlopen(CommandLine.arguments[1], RTLD_NOW)!
let helper = dlopen(CommandLine.arguments[2], RTLD_NOW)!
let settle = unsafeBitCast(dlsym(lib, "hao_sv_settled_node")!, to: Settle.self)
let prepare = unsafeBitCast(dlsym(helper, "svsettle_prepare")!, to: Prepare.self)

// A cold nested enum must defer descendants to the graph, even beyond the
// graph depth cap. This checks the bounded contract, not a wall-time limit.
@_semantics("optimize.sil.specialize.generic.never") @inline(never)
func nested<T>(_ type: T.Type, _ left: Int, _ depth: Int) {
    if left > 0 { nested(Choice<T>.self, left - 1, depth); return }
    let md = unsafeBitCast(type, to: UnsafeRawPointer.self)
    var whole: Int32 = -1
    precondition(settle(md, &whole) == 1)
    precondition(whole == (depth == 1 ? 1 : 0))
    print("cold", depth, "whole", whole)
}
for depth in [1, 8, 32, 128, 512, 1025] { nested(Item.self, depth, depth) }

func checked<T>(_ type: T.Type, _ expected: Int32) {
    let md = unsafeBitCast(type, to: UnsafeRawPointer.self)
    precondition(prepare(md) == expected)
    precondition(prepare(md) == expected) // kept result, not another graph walk
}
// A finite nested enum graph converges; an unsettled nil or a struct wrapping
// it never becomes whole merely because its parent enum's layout is known.
checked(Choice<Choice<Item>>.self, 1)
var whole: Int32 = -1
let outer = unsafeBitCast(Choice<Choice<Item>>.self, to: UnsafeRawPointer.self)
precondition(settle(outer, &whole) == 1 && whole == 1)
checked(Choice<Choice<Item??>>.self, 0)
let unresolved = unsafeBitCast(Choice<Choice<Item??>>.self, to: UnsafeRawPointer.self)
precondition(settle(unresolved, &whole) == 1 && whole == 0)
checked(Choice<Wrapped<Choice<Item??>>>.self, 0)
checked(Choice<Wrapped<Choice<Item>>>.self, 1)
print("svsettle: PASS")
