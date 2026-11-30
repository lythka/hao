// Native implementations of Swift entry points absent from Intel overlays.
// Loaded only when a guest imports one of those entry points, not by libhao's
// ordinary startup. Swift manages generic buffer callbacks and Array ownership.
import Accelerate

// The original entry point constrains U.Element to Float16. Intel Swift cannot
// name that type, but its guest metadata has the binary16 layout installed by
// swift.c. Keep U generic: callers may supply any AccelerateBuffer conformance.
@_silgen_name("hao_swift_float16_to_float")
public func float16ToFloat<U: AccelerateBuffer>(_ source: U) -> [Float] {
    precondition(MemoryLayout<U.Element>.stride == 2)
    return source.withUnsafeBufferPointer { input in
        if input.isEmpty { return [] }
        return Array<Float>(unsafeUninitializedCapacity: input.count) { output, initialized in
            var src = vImage_Buffer(data: UnsafeMutableRawPointer(mutating: input.baseAddress!),
                                    height: 1, width: UInt(input.count), rowBytes: input.count * 2)
            var dst = vImage_Buffer(data: output.baseAddress!, height: 1,
                                    width: UInt(input.count), rowBytes: input.count * 4)
            let error = vImageConvert_Planar16FtoPlanarF(&src, &dst, vImage_Flags(kvImageNoFlags))
            precondition(error == kvImageNoError)
            initialized = input.count
        }
    }
}
