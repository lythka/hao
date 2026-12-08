import Foundation

// Exercise the real certification entry, including concurrent aggregation,
// snapshot reset, fork-child reset and a bounded table's drop accounting.
typealias Convert = @convention(c) (UnsafeRawPointer, UnsafeMutableRawPointer, UInt64, Bool,
    UnsafePointer<CChar>?, UInt64, UInt64) -> Void
typealias Report = @convention(c) (UnsafeMutablePointer<FILE>) -> Void
typealias InitOptions = @convention(c) (UnsafePointer<CChar>?) -> Void
typealias ResetChild = @convention(c) () -> Void
guard CommandLine.arguments.count == 3,
      let lib = dlopen(CommandLine.arguments[1], RTLD_NOW),
      let convertSymbol = dlsym(lib, "hao_swift_call_value") else { exit(2) }
guard let reportSymbol = dlsym(lib, "hao_swift_value_profile_report") else {
    print("svroutes: PASS profiling excluded"); exit(0)
}
let convert = unsafeBitCast(convertSymbol, to: Convert.self)
let report = unsafeBitCast(reportSymbol, to: Report.self)
let initOptions = unsafeBitCast(dlsym(lib, "hao_opts_init")!, to: InitOptions.self)
let resetChild = unsafeBitCast(dlsym(lib, "hao_swift_value_fork_child")!, to: ResetChild.self)
initOptions(nil)
let metadata = unsafeBitCast(UInt64.self, to: UnsafeRawPointer.self)
let address = UInt64(UInt(bitPattern: convertSymbol))
func call(_ toGuest: Bool, _ caller: UInt64 = 0) {
    var value: UInt64 = 123
    withUnsafeMutablePointer(to: &value) { raw in
        convert(metadata, raw, 8, toGuest, nil, caller, address)
    }
    precondition(value == 123)
}
func snapshot(_ name: String) {
    let file = fopen(CommandLine.arguments[2] + "/" + name, "w")!
    report(file); fclose(file)
}
for _ in 0..<7 { call(false) }
for _ in 0..<5 { call(true) }
DispatchQueue.concurrentPerform(iterations: 4) { _ in
    for _ in 0..<100 { call(false) }
}
// Storage is raw bytes: neither architecture's nil is destroyed as a Swift value.
let optional = unsafeBitCast(Optional<Optional<NSObject>>.self, to: UnsafeRawPointer.self)
var nilBits: UInt64 = 1
withUnsafeMutablePointer(to: &nilBits) {
    convert(optional, $0, 8, false, nil, 0, address)
    precondition($0.pointee == 2)
    convert(optional, $0, 8, true, nil, 0, address)
    precondition($0.pointee == 1)
}
snapshot("first")
snapshot("empty")
call(false)
resetChild() // Exercise the runtime's fork-child reset hook without forking Swift.
snapshot("child-empty")
call(true)
snapshot("child")
// Distinct synthetic caller identities, never executed or dereferenced.
for caller in 1...17000 { call(false, UInt64(caller) * 4) }
snapshot("full")
snapshot("after-full")
// Enum layout facts: one record per type, then answers from it (Enum.c).
typealias SingleEnum = @convention(c) (UnsafeRawPointer, UnsafeMutablePointer<UnsafeRawPointer?>,
    UnsafeMutablePointer<UInt32>) -> Int32
enum One<T> { case empty, payload(T) }
let enumReport = unsafeBitCast(dlsym(lib, "hao_sv_enum_facts_report")!, to: Report.self)
let single = unsafeBitCast(dlsym(lib, "hao_sv_single_payload_enum")!, to: SingleEnum.self)
func enumSnapshot(_ name: String) {
    let file = fopen(CommandLine.arguments[2] + "/" + name, "w")!
    enumReport(file); fclose(file)
}
enumSnapshot("enum-before")
let one = unsafeBitCast(One<NSObject>.self, to: UnsafeRawPointer.self)
for _ in 0..<3 {
    var found: UnsafeRawPointer?
    var count: UInt32 = 0
    precondition(single(one, &found, &count) == 1 && count == 1)
}
enumSnapshot("enum-facts")
enumSnapshot("enum-after")
print("svroutes: PASS counters exercised")
