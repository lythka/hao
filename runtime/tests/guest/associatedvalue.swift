import Foundation
import SRLib

// Guest hash/equality witnesses read the field in the guest's representation,
// even when native generic code owns the enclosing value.
struct Key: Hashable {
    let text: String??
    let date: Date?
    func hash(into hasher: inout Hasher) {
        switch text {
        case .none: hasher.combine(0)
        case .some(.none): hasher.combine(1)
        case .some(.some(let text)): hasher.combine(2); hasher.combine(text)
        }
    }
}
struct KeySource: Source { let value: Key }
struct OptionalSource: Source { let value: Key? }
struct NativeSource: Source { let value: String?? }
struct TupleSource: Source { let value: (Key, String??) }

func check(_ text: String??) {
    let key = Key(text: text, date: nil)
    print("key", keyCount(KeySource(value: key)))
    print("optional", keyCount(OptionalSource(value: key)))
    print("native", nilKind(NativeSource(value: text)))
    print("tuple", tupleKind(TupleSource(value: (key, text))))
}
check(nil)
check(.some(nil))
check(.some(.some("hello")))
print("empty", keyCount(OptionalSource(value: nil)))
