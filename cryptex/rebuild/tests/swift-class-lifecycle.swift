// Workload of tests/swift-class-lifecycle.c: real objects of generic classes made, used and destroyed in this
// process (Regex's Program and its ProgramBox over Substring, AnyRegexOutput and a labeled tuple output).
@_cdecl("class_lifecycle_workload")
public func classLifecycleWorkload(_ rounds: Int) -> Int {
  var hits = 0
  for i in 0..<rounds {
    let text = "abc\(i) client"
    if text.starts(with: try! Regex("abc", as: Substring.self)) { hits += 1 }
    if let match = text.firstMatch(of: try! Regex("a(b)c")) { hits += match.count }
    if text.contains(try! Regex("(?<client>c)", as: (Substring, client: Substring).self)) { hits += 1 }
  }
  return hits
}
