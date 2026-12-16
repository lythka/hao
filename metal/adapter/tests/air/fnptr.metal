// Function pointers (test_fnptr.py, fnptr_gpu.m): one function per build, as 27's Metal hands a pipeline's linked
// functions to the compiler (each in a module of its own). -DFN_<NAME> builds a visible function, -DK_<NAME> a kernel.
// The kernels name the functions they link only by declaration ([[visible]], no body).
#include <metal_stdlib>
using namespace metal;
[[visible]] float add_one(float x);
[[visible]] float twice(float x);
[[visible]] float neg(float x);
[[visible]] int iadd(int x);
[[visible]] void store3(device float *p, float x);
[[visible]] float priv_fn(float x);
#ifdef FN_ADD_ONE
[[visible]] float add_one(float x) { return x + 1.0f; }
#endif
#ifdef FN_TWICE
[[visible]] float twice(float x) { return x * 2.0f; }
#endif
#ifdef FN_NEG
[[visible]] float neg(float x) { return -x; }
#endif
#ifdef FN_IADD
[[visible]] int iadd(int x) { return x + 100; }
#endif
#ifdef FN_STORE3
[[visible]] void store3(device float *p, float x) { *p = x * 3.0f; }
#endif
#ifdef FN_PRIV_FN
[[visible]] float priv_fn(float x) { return x * 5.0f + 1.0f; }
#endif
// entry sel[i] of the table, -1 past its size
#ifdef K_TABLE
kernel void k_table(device float *a [[buffer(0)]], visible_function_table<float(float)> t [[buffer(1)]],
                    device const uint *sel [[buffer(2)]], uint i [[thread_position_in_grid]]) {
  a[i] = sel[i] < t.size() ? t[sel[i]](a[i]) : -1.0f;
}
#endif
// -2 for a null table, else its size
#ifdef K_ISNULL
kernel void k_isnull(device float *a [[buffer(0)]], visible_function_table<float(float)> t [[buffer(1)]],
                     uint i [[thread_position_in_grid]]) {
  a[i] = is_null_visible_function_table(t) ? -2.0f : float(t.size());
}
#endif
// addresses taken in the kernel: add_one, twice, neg by sel[i] % 3
#ifdef K_ADDR
kernel void k_addr(device float *a [[buffer(0)]], device const uint *sel [[buffer(2)]], uint i [[thread_position_in_grid]]) {
  uint s = sel[i] % 3;
  float (*f)(float) = s == 0 ? add_one : s == 1 ? twice : neg;
  a[i] = f(a[i]);
}
#endif
// a void function through a table, writing through its pointer argument
#ifdef K_VOID
kernel void k_void(device float *a [[buffer(0)]], visible_function_table<void(device float *, float)> t [[buffer(1)]],
                   uint i [[thread_position_in_grid]]) {
  t[0](a + i, a[i]);
}
#endif
// a private linked function, called by name
#ifdef K_DIRECT
kernel void k_direct(device float *a [[buffer(0)]], uint i [[thread_position_in_grid]]) { a[i] = priv_fn(a[i]); }
#endif
// two tables of two function types in one kernel
#ifdef K_MIXED
kernel void k_mixed(device float *a [[buffer(0)]], visible_function_table<float(float)> t [[buffer(1)]],
                    device const uint *sel [[buffer(2)]], visible_function_table<int(int)> ti [[buffer(3)]],
                    uint i [[thread_position_in_grid]]) {
  a[i] = t[sel[i] % 2](a[i]) + float(ti[0](int(i)));
}
#endif
// a fragment stage reading a table (render pipelines: one request per stage)
#ifdef K_FRAGMENT
fragment float4 f_table(float4 pos [[position]], visible_function_table<float(float)> t [[buffer(0)]]) {
  return float4(t[0](pos.x));
}
#endif
