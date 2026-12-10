// Another image with its own copy of an imported C type's metadata
// (tests/host/swmd_real_c.h): asked first, its copy becomes the canonical
// one, so the fixture library's copy is never canonical.
@_cdecl("other_cmode") public func otherCMode() -> UnsafeRawPointer { unsafeBitCast(swmd_c_mode.self, to: UnsafeRawPointer.self) }
