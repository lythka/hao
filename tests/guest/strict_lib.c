/* tests/guest/strict.sh: a native helper library (x86_64 and arm64). sk_twice has no description hao can use (no
 * interface unit, no table row): its route is inferred from guest code (UNKNOWN). sk_apply calls a function
 * pointer; the unit strict.sh writes for the check run leaves that slot out of its mask, which
 * HAO_BRIDGE_CHECK=1 names. */
int sk_twice(int v) { return 2 * v; }
int sk_apply(int (*f)(int), int v) { return f(v); }
