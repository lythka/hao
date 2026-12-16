// Host probe for libargbuf's argument-buffer sampler handles (src/device/argbuf.m samplerTake, agb_sampler_install):
// installed on the host GPU's device class, under Rosetta. Prints one line per check: NAME VALUE.
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
int32_t agb_sampler_handle(id sampler);
void agb_sampler_install(Class dev);

static MTLSamplerDescriptor *desc(float lodMax, BOOL ab) {
    MTLSamplerDescriptor *d = [MTLSamplerDescriptor new];
    d.lodMaxClamp = lodMax; d.supportArgumentBuffers = ab;
    return d;
}
int main(void) {
    @autoreleasepool {
        id<MTLDevice> dev = MTLCreateSystemDefaultDevice();
        if (!dev) { printf("no_device 1\n"); return 0; }
        agb_sampler_install([(id)dev class]);
        printf("max %lu\n", (unsigned long)dev.maxArgumentBufferSamplerCount);
        // the slots' lifetime with objects this probe owns outright (Metal may keep its sampler states)
        @autoreleasepool {
            NSMutableArray *objs = [NSMutableArray new];
            NSMutableString *hs = [NSMutableString new];
            for (int i = 0; i < 7; i++) { NSObject *o = [NSObject new]; [objs addObject:o]; [hs appendFormat:@"%s%d", i ? "," : "", agb_sampler_handle(o)]; }
            printf("objects %s\n", hs.UTF8String);               // six slots, the seventh refused
            @autoreleasepool { [objs replaceObjectAtIndex:4 withObject:NSNull.null]; }
            printf("object_after_free %d\n", agb_sampler_handle(objs[6]));
            [objs removeAllObjects];
        }
        NSMutableArray *held = [NSMutableArray new];
        NSMutableString *hs = [NSMutableString new];
        for (int i = 0; i < 6; i++) {                          // the limit: six descriptors, each its own slot
            id<MTLSamplerState> s = [dev newSamplerStateWithDescriptor:desc(10 + i, YES)];
            [held addObject:s ?: (id)NSNull.null];
            [hs appendFormat:@"%s%d", i ? "," : "", s ? agb_sampler_handle(s) : -9];
        }
        printf("handles %s\n", hs.UTF8String);
        @autoreleasepool {                                     // limit + 1: a seventh descriptor is not made
            id<MTLSamplerState> s7 = [dev newSamplerStateWithDescriptor:desc(99, YES)];
            printf("seventh %s\n", s7 ? "made" : "nil");
        }
        id<MTLSamplerState> same = [dev newSamplerStateWithDescriptor:desc(12, YES)];   // equivalent to the third: shares
        printf("equivalent %d\n", same ? agb_sampler_handle(same) : -9);
        id<MTLSamplerState> plain = [dev newSamplerStateWithDescriptor:desc(50, NO)];   // made, but no slot to encode it
        printf("plain_made %s\n", plain ? "yes" : "no");
        printf("plain_handle %d\n", plain ? agb_sampler_handle(plain) : -9);
    }
    return 0;
}
