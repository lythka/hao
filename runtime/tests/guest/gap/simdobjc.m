// Objective-C methods with SIMD matrix and quaternion types. Their type encodings
// carry no vector types ({?=[4]} for simd_float4x4, {?=} for simd_quatf); the
// bridge takes the full encodings from src/gen/vecmeth_gen.inc (src/bridge/abi/vecsig.c). SceneKit is loaded in a command-line process; no
// window is created.
// build: -framework Foundation -framework SceneKit
#import <Foundation/Foundation.h>
#import <SceneKit/SceneKit.h>
int main(void) {
    @autoreleasepool {
        SCNNode *n = [SCNNode node];
        n.position = SCNVector3Make(1, 2, 3);
        simd_float4x4 m = n.simdTransform;
        printf("simdTransform %.1f %.1f %.1f\n", m.columns[3].x, m.columns[3].y, m.columns[3].z);
        n.simdTransform = matrix_identity_float4x4;
        printf("set simdTransform %.1f\n", n.position.x);
        n.simdOrientation = simd_quaternion(0.5f, simd_make_float3(0, 1, 0));
        simd_quatf q = n.simdOrientation;
        printf("simdOrientation %.3f %.3f\n", q.vector.y, q.vector.w);
    }
    return 0;
}
