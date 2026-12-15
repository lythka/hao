// The function linked.metal's kernel calls, in a library of its own (the linked case, test.m).
#include <metal_stdlib>
using namespace metal;
[[visible]] float custom_fn(float x) { return x * 2.0f + 1.0f; }
