import Darwin
import Dispatch
struct Token { var value: Int64 }
typealias Fixture = @convention(c) (UnsafeRawPointer, UnsafePointer<CChar>, Int32, UInt32) -> UnsafeRawPointer?
let depth: UInt32 = UInt32(CommandLine.arguments[3])!
if let address = dlsym(UnsafeMutableRawPointer(bitPattern: -2), "hao_swmd_fixture") {
    let fixture = unsafeBitCast(address, to: Fixture.self)
    let mode = Int32(CommandLine.arguments[2])!
    if mode == 3 || mode == 5 {
        let first = unsafeBitCast(Optional<Token>.self, to: UnsafeRawPointer.self)
        if mode == 3 {
            let second = unsafeBitCast(Optional<Optional<Token>>.self, to: UnsafeRawPointer.self)
            precondition(first != second)
        }
    }
    let argument = unsafeBitCast(Token.self, to: UnsafeRawPointer.self)
    func invoke() -> UnsafeRawPointer? {
        CommandLine.arguments[1].withCString { fixture(argument, $0, mode == 6 ? 6 : mode == 0 ? 0 : 1, depth) }
    }
    let result: UnsafeRawPointer?
    if mode == 4 {
        let results = UnsafeMutablePointer<UnsafeRawPointer?>.allocate(capacity: 8)
        results.initialize(repeating: nil, count: 8)
        DispatchQueue.concurrentPerform(iterations: 8) { results[$0] = invoke() }
        result = results[0]
        for i in 0..<8 { precondition(results[i] == result) }
        results.deinitialize(count: 8); results.deallocate()
    } else { result = invoke() }
    if mode == 6 { precondition(result == argument) }
    else if mode == 2 { precondition(result == nil) }
    else {
        precondition(result != nil)
        let actual = depth == 1 ? unsafeBitCast(Optional<Token>.self, to: UnsafeRawPointer.self) :
                                 unsafeBitCast(Optional<Optional<Token>>.self, to: UnsafeRawPointer.self)
        precondition(result == actual)
    }
}
@inline(never) func copy<T>(_ value: T) -> T { value }
let some: Token? = Token(value: 42)
let none: Token? = nil
let outer: Token?? = .some(nil)
let nested: Token?? = .some(some)
precondition(copy(some)!.value == 42)
precondition(copy(none) == nil)
precondition(copy(outer) != nil && copy(outer)! == nil)
precondition(copy(nested)!!.value == 42)
print("swmd: values and canonical identity PASS")
