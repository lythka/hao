// Guest-made `Data?` values read by native code inside an `Any` or an Array
// (tests/guest/svanyopt.sh). A `Data?` nil is byte 15 0xf0 on arm64 and 0xff
// on x86_64; native Foundation reads the arm64 nil as an empty Data. The
// `control` lines pass a value native code receives as a lent argument (a
// native generic function's formal argument), which the walk converts; the
// `storage` lines hand native code array storage the guest filled (print's
// `[Any]`, an `[Data?]`, a dictionary), whose elements no boundary converts.
import Foundation

@inline(never) func boxed<T>(_ v: T) -> Any { v }

@main struct Main {
    static func main() {
        setbuf(stdout, nil)
        let none: Data? = nil, empty: Data? = Data(), three: Data? = Data([1, 2, 3])
        let any: Any = none as Any
        print("control", String(describing: any), String(describing: none), String(describing: boxed(none)))
        print("control", String(describing: empty as Any), String(describing: three as Any))
        print("storage any", none as Any)
        print("storage boxed", boxed(none))
        print("storage some", empty as Any, three as Any)
        print("storage array", [none, empty, three])
        print("storage anyarray", [any, three as Any])
        print("storage dictionary", ["k": none as Any])
        debugPrint("storage debug", any)
        var s = ""; print(any, to: &s); print("storage stream", s)
    }
}
