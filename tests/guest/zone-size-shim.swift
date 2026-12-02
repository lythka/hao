// An allocator shim (as Chromium's) replaces the default malloc zone's
// functions with the program's own: native libmalloc then calls program code
// for every size query, including ones made while a Swift box that holds
// closures crosses into native code.
import Darwin

typealias SizeFn = @convention(c) (UnsafeMutablePointer<malloc_zone_t>?, UnsafeRawPointer?) -> Int
var originalSize: SizeFn?

func wrapDefaultZone() -> Bool {
    var zones: UnsafeMutablePointer<vm_address_t>?
    var count: UInt32 = 0
    guard malloc_get_all_zones(mach_task_self_, nil, &zones, &count) == KERN_SUCCESS, count > 0,
          let zone = UnsafeMutablePointer<malloc_zone_t>(bitPattern: UInt(zones![0])) else { return false }
    let page = Int(vm_page_size)
    let base = UnsafeMutableRawPointer(bitPattern: UInt(bitPattern: zone) & ~UInt(page - 1))
    // Left writable: the page can hold the zone's live state as well.
    guard mprotect(base, page, PROT_READ | PROT_WRITE) == 0 else { return false }
    originalSize = zone.pointee.size
    zone.pointee.size = { z, p in originalSize!(z, p) }
    return true
}

@inline(never) func numbers(_ limit: Int) -> AnySequence<Int> {
    AnySequence {
        var n = 0
        return AnyIterator<Int> { defer { n += 1 }; return n < limit ? n : nil }
    }
}
@inline(never) func iterate(_ seq: AnySequence<Int>) -> [Int] { Array(seq) }

print("wrapped", wrapDefaultZone())
print("sequence", iterate(numbers(5)))
var total = 0
for _ in 0..<200 { total += iterate(numbers(5)).reduce(0, +) }
print("reuse", total)
let p = malloc(48)!
print("malloc_size", malloc_size(p) >= 48)
free(p)
