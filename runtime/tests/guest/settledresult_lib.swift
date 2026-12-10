// Native generic code that reads a guest conformance's associated-type getter (tests/guest/settledresult.sh).
public protocol Source { associatedtype Value; var value: Value { get } }
public func describe<S: Source>(_ s: S) -> String { "\(s.value)" }
public func pair<S: Source>(_ s: S) -> [S.Value] { [s.value, s.value] }

public func keyCount<S: Source>(_ source: S) -> Int where S.Value: Hashable {
    var keys: [S.Value: Int] = [:]
    keys[source.value] = 1
    keys[source.value] = 2
    return keys.count
}
public func nilKind<S: Source>(_ source: S) -> Int where S.Value == String?? {
    switch source.value {
    case .none: return 0
    case .some(.none): return 1
    case .some(.some): return 2
    }
}
public func tupleKind<S: Source, K: Hashable>(_ source: S) -> Int where S.Value == (K, String??) {
    let value = source.value
    let keys = [value.0: 1]
    switch value.1 {
    case .none: return keys.count * 10
    case .some(.none): return keys.count * 10 + 1
    case .some(.some): return keys.count * 10 + 2
    }
}
