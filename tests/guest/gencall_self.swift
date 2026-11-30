// Changing self's metadata must never change the integer argument's encoding.
import GCLib
@inline(never) func check(_ metadata: Any.Type) {
    print(MetadataCarrier(metadata).describe((UInt(0), UInt(1))))
}
@main struct Main {
    static func main() {
        check(String??.self)
        check((UInt, UInt).self)
        check(String??.self)
        for metadata in [String??.self, (UInt, UInt).self, Int??.self] as [Any.Type] {
            var quad = MetadataQuad(metadata, String??.self, (UInt, UInt).self, Int??.self)
            print(quad.describe((UInt(0), UInt(1))))
            print(quad.spilled((UInt(0), UInt(1)), 1, 2, 3, 4))
            print(quad.change((UInt(0), UInt(1))))
        }
        // A valid type must not disappear from the candidate set at an arbitrary tuple-count limit.
        let largeTuple = (
            UInt(0), UInt(1), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0),
            UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0),
            UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0),
            UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0),
            UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0),
            UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0),
            UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0),
            UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0), UInt(0),
            UInt(0)
        )
        print(MetadataCarrier(String??.self).describe(largeTuple))
        // Fixed-position free and static calls must still convert nested nils.
        print(describeFree(nil as String??, 9))
        print(Box.describeStatic(nil as String??, 10))
        switch G<Int>.absent(String?.self) {
        case .none: print("static result nil")
        case .some(.none): print("static result some(nil)")
        case .some(.some(let value)): print("static result", value)
        }
    }
}
