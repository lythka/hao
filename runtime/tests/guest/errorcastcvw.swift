// An error enum with 76 payload cases, native layout-string witnesses and a
// 72-byte largest payload. Exercise casts beyond the value walk's case bound.
import Foundation

struct CastRecord {
    var identifier: String
    var version: Int64
    var digest: Data
    var path: String?
}
enum CastError: Error {
    case text00(String)
    case text01(String)
    case text02(String)
    case text03(String)
    case text04(String)
    case text05(String)
    case text06(String)
    case text07(String)
    case text08(String)
    case text09(String)
    case text10(String)
    case text11(String)
    case text12(String)
    case text13(String)
    case text14(String)
    case text15(String)
    case text16(String)
    case text17(String)
    case text18(String)
    case text19(String)
    case text20(String)
    case text21(String)
    case text22(String)
    case text23(String)
    case text24(String)
    case text25(String)
    case text26(String)
    case text27(String)
    case text28(String)
    case text29(String)
    case text30(String)
    case text31(String)
    case text32(String)
    case text33(String)
    case text34(String)
    case text35(String)
    case text36(String)
    case text37(String)
    case text38(String)
    case text39(String)
    case text40(String)
    case text41(String)
    case text42(String)
    case text43(String)
    case text44(String)
    case text45(String)
    case text46(String)
    case text47(String)
    case text48(String)
    case text49(String)
    case text50(String)
    case text51(String)
    case text52(String)
    case text53(String)
    case text54(String)
    case text55(String)
    case text56(String)
    case text57(String)
    case text58(String)
    case text59(String)
    case text60(String)
    case text61(String)
    case text62(String)
    case text63(String)
    case text64(String)
    case text65(String)
    case nested([CastError])
    case pair(String, String)
    case triple(String, String, String)
    case request([String], String)
    case names(Set<String>)
    case status(Int32)
    case resource(Int32, String)
    case signing(String, Int32?)
    case record(CastRecord, String)
    case cache([String], [String: [String]])
    case empty
}

@inline(never) func value(_ i: Int) -> CastError {
    switch i {
    case 0: return .text00("text-0")
    case 1: return .text01("text-1")
    case 2: return .text02("text-2")
    case 3: return .text03("text-3")
    case 4: return .text04("text-4")
    case 5: return .text05("text-5")
    case 6: return .text06("text-6")
    case 7: return .text07("text-7")
    case 8: return .text08("text-8")
    case 9: return .text09("text-9")
    case 10: return .text10("text-10")
    case 11: return .text11("text-11")
    case 12: return .text12("text-12")
    case 13: return .text13("text-13")
    case 14: return .text14("text-14")
    case 15: return .text15("text-15")
    case 16: return .text16("text-16")
    case 17: return .text17("text-17")
    case 18: return .text18("text-18")
    case 19: return .text19("text-19")
    case 20: return .text20("text-20")
    case 21: return .text21("text-21")
    case 22: return .text22("text-22")
    case 23: return .text23("text-23")
    case 24: return .text24("text-24")
    case 25: return .text25("text-25")
    case 26: return .text26("text-26")
    case 27: return .text27("text-27")
    case 28: return .text28("text-28")
    case 29: return .text29("text-29")
    case 30: return .text30("text-30")
    case 31: return .text31("text-31")
    case 32: return .text32("text-32")
    case 33: return .text33("text-33")
    case 34: return .text34("text-34")
    case 35: return .text35("text-35")
    case 36: return .text36("text-36")
    case 37: return .text37("text-37")
    case 38: return .text38("text-38")
    case 39: return .text39("text-39")
    case 40: return .text40("text-40")
    case 41: return .text41("text-41")
    case 42: return .text42("text-42")
    case 43: return .text43("text-43")
    case 44: return .text44("text-44")
    case 45: return .text45("text-45")
    case 46: return .text46("text-46")
    case 47: return .text47("text-47")
    case 48: return .text48("text-48")
    case 49: return .text49("text-49")
    case 50: return .text50("text-50")
    case 51: return .text51("text-51")
    case 52: return .text52("text-52")
    case 53: return .text53("text-53")
    case 54: return .text54("text-54")
    case 55: return .text55("text-55")
    case 56: return .text56("text-56")
    case 57: return .text57("text-57")
    case 58: return .text58("text-58")
    case 59: return .text59("text-59")
    case 60: return .text60("text-60")
    case 61: return .text61("text-61")
    case 62: return .text62("text-62")
    case 63: return .text63("text-63")
    case 64: return .text64("text-64")
    case 65: return .text65("text-65")
    case 66: return .nested([.text00("nested"), .empty])
    case 67: return .pair("left", "right")
    case 68: return .triple("one", "two", "three")
    case 69: return .request(["a", "b"], "request")
    case 70: return .names(["b", "a"])
    case 71: return .status(-17)
    case 72: return .resource(-23, "resource")
    case 73: return .signing("signing", nil)
    case 74: return .record(CastRecord(identifier: "id", version: 42, digest: Data([1, 2, 3]), path: nil), "failed")
    case 75: return .cache(["a", "b"], ["a": ["c"]])
    default: return .empty
    }
}
@inline(never) func fail(_ i: Int) throws { throw value(i) }
@inline(never) func describe(_ e: CastError) -> String {
    switch e {
    case .text00(let s),
         .text01(let s),
         .text02(let s),
         .text03(let s),
         .text04(let s),
         .text05(let s),
         .text06(let s),
         .text07(let s),
         .text08(let s),
         .text09(let s),
         .text10(let s),
         .text11(let s),
         .text12(let s),
         .text13(let s),
         .text14(let s),
         .text15(let s),
         .text16(let s),
         .text17(let s),
         .text18(let s),
         .text19(let s),
         .text20(let s),
         .text21(let s),
         .text22(let s),
         .text23(let s),
         .text24(let s),
         .text25(let s),
         .text26(let s),
         .text27(let s),
         .text28(let s),
         .text29(let s),
         .text30(let s),
         .text31(let s),
         .text32(let s),
         .text33(let s),
         .text34(let s),
         .text35(let s),
         .text36(let s),
         .text37(let s),
         .text38(let s),
         .text39(let s),
         .text40(let s),
         .text41(let s),
         .text42(let s),
         .text43(let s),
         .text44(let s),
         .text45(let s),
         .text46(let s),
         .text47(let s),
         .text48(let s),
         .text49(let s),
         .text50(let s),
         .text51(let s),
         .text52(let s),
         .text53(let s),
         .text54(let s),
         .text55(let s),
         .text56(let s),
         .text57(let s),
         .text58(let s),
         .text59(let s),
         .text60(let s),
         .text61(let s),
         .text62(let s),
         .text63(let s),
         .text64(let s),
         .text65(let s): return s
    case .nested(let a): return "nested " + a.map(describe).joined(separator: ",")
    case .pair(let a, let b): return "pair \(a) \(b)"
    case .triple(let a, let b, let c): return "triple \(a) \(b) \(c)"
    case .request(let a, let b): return "request \(a) \(b)"
    case .names(let a): return "names \(a.sorted())"
    case .status(let n): return "status \(n)"
    case .resource(let n, let s): return "resource \(n) \(s)"
    case .signing(let s, let n): return "signing \(s) \(n.map(String.init) ?? "nil")"
    case .record(let r, let s): return "record \(r.identifier) \(r.version) \(Array(r.digest)) \(r.path ?? "nil") \(s)"
    case .cache(let a, let b): return "cache \(a) \(b["a"] ?? [])"
    case .empty: return "empty"
    }
}
// This payload has no padding or pointers: small strings, inline Data, Int64,
// and a nil String?. All 73 bytes can be compared across processes and CPUs.
@inline(never) func bytes(_ e: CastError) -> String {
    withUnsafeBytes(of: e) { $0.map { String(format: "%02x", $0) }.joined() }
}
print("layout \(MemoryLayout<CastError>.size) \(MemoryLayout<CastError>.stride)")
print("before " + bytes(value(74)))
for i in 0..<77 {
    do { try fail(i) }
    catch let e as CastError {
        print(i, "catch", describe(e))
        if i == 74 { print("catch-bytes " + bytes(e)) }
    }
    catch { fatalError("typed catch failed") }
    do { try fail(i) }
    catch {
        guard let e = error as? CastError else { fatalError("conditional cast failed") }
        print(i, "as?", describe(e))
        if i == 74 { print("cast-bytes " + bytes(e)) }
        withExtendedLifetime(error) {}
    }
}
