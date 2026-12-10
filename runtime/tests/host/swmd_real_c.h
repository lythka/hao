/* Imported C types for tests/host/swmd_real.swift: each Swift image that
 * uses one carries its own copy of its metadata, uniqued by
 * swift_getForeignTypeMetadata (foreign arguments, src/bridge/swift/swmd_ready.h). */
struct swmd_c_point { int x, y; };
struct swmd_c_point2 { int x, y; };   /* the same layout: a template for Pair<swmd_c_point> */
typedef enum __attribute__((enum_extensibility(closed))) swmd_c_mode : long { swmd_c_a, swmd_c_b } swmd_c_mode;
typedef enum __attribute__((enum_extensibility(closed))) swmd_c_mode2 : long { swmd_c_a2, swmd_c_b2 } swmd_c_mode2;
