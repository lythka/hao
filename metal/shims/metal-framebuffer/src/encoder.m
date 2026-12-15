// Ordered encoder half of the AIR lowering ABI, shared by the driver and probes.
// Pipelines are selected by synthesized reflection, never client/function names.
#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#import <objc/runtime.h>
#include <os/log.h>
#include <stdatomic.h>
#import "frontend.h"

typedef id (*FBNewPipeline)(id,SEL,id,NSUInteger,id *,NSError **) __attribute__((ns_returns_retained));
typedef id (*FBNewQueue)(id,SEL) __attribute__((ns_returns_retained));
typedef id (*FBNewQueueCount)(id,SEL,NSUInteger) __attribute__((ns_returns_retained));

static char pipelineKey, encoderKey, hooksKey, parallelKey, parallelHooksKey, deviceHooksKey, queueHooksKey, commandHooksKey;
enum { FBBufferSlots = 31, FBTextureSlots = 128, FBAttachments = 8 };
// What the client last bound to one buffer slot: a retained buffer and offset, or a copy of inline bytes.
typedef struct { CFTypeRef buffer; NSUInteger offset, length, capacity; void *bytes; BOOL inlineBytes; } FBBuffer;
typedef struct { NSUInteger level, slice, depthPlane; } FBSubresource;
@interface FBPipeline : NSObject { @public NSArray<NSDictionary *> *bindings; NSInteger vertex, fragment; } @end
@implementation FBPipeline @end
// Every render encoder has one of these and every bind goes through it, also in passes that never use a
// lowered pipeline: fixed slots, no object per bind. What only a lowered draw needs is made by the first one.
@interface FBState : NSObject { @public
    BOOL tracked, busy;
    NSUInteger layers;
    id<MTLTexture> attachments[FBAttachments];
    FBSubresource subresources[FBAttachments];
    NSArray<NSDictionary *> *bindings;
    NSInteger vertexDrawSlot, fragmentDrawSlot;
    MTLWinding winding;
    uint64_t textureMask[2], overridden[2];
    CFTypeRef textures[FBTextureSlots];
    uint32_t bufferMask[2];
    FBBuffer buffers[2][FBBufferSlots];   // [0] fragment, [1] vertex
    NSMutableArray *resources;
    NSMutableDictionary *views;
    id<MTLCommandBuffer> command;         // NULL for a parallel pass's child: its parent's handler keeps this state
} @end
@implementation FBState
- (instancetype)init { if ((self = [super init])) { vertexDrawSlot = -1; fragmentDrawSlot = -1; } return self; }
- (void)dealloc {
    for (int w = 0; w < 2; ++w) for (uint64_t m = textureMask[w]; m; m &= m - 1) CFRelease(textures[w * 64 + __builtin_ctzll(m)]);
    for (int v = 0; v < 2; ++v) for (uint32_t m = bufferMask[v]; m; m &= m - 1) {
        FBBuffer *b = &buffers[v][__builtin_ctz(m)];
        if (b->buffer) CFRelease(b->buffer);
        free(b->bytes);
    }
}
@end
static void keepTexture(FBState *state, id texture, NSUInteger slot) {
    if (!state || slot >= FBTextureSlots) return;
    CFTypeRef old = state->textures[slot], new = (__bridge CFTypeRef)texture;
    if (old == new) return;
    if (new) CFRetain(new);
    state->textures[slot] = new;
    if (new) state->textureMask[slot / 64] |= 1ull << (slot % 64); else state->textureMask[slot / 64] &= ~(1ull << (slot % 64));
    if (old) CFRelease(old);
}
static void keepBuffer(FBState *state, BOOL vertex, id buffer, NSUInteger offset, NSUInteger slot) {
    if (!state || slot >= FBBufferSlots) return;
    FBBuffer *b = &state->buffers[vertex][slot];
    CFTypeRef old = b->buffer, new = (__bridge CFTypeRef)buffer;
    if (old != new) { if (new) CFRetain(new); b->buffer = new; if (old) CFRelease(old); }
    b->offset = offset; b->inlineBytes = NO; state->bufferMask[vertex] |= 1u << slot;
}

static NSString *const FBUnsupported = @"FramebufferEmulationUnsupported";
static void fail(NSString *why) {
    @throw [NSException exceptionWithName:FBUnsupported reason:why userInfo:nil];
}
// A draw the lowering cannot serve (layered or 3D depth-plane input, indirect draws with framebuffer input, a missing
// attachment) is not encoded: the draw is dropped and the reason logged once, as a device without the feature would
// give no pixels, instead of an exception that ends the process.
static void refused(NSString *why) {
    static NSMutableSet *seen; static os_log_t log;
    @synchronized(FBState.class) {
        if (!seen) { seen = [NSMutableSet new]; log = os_log_create("org.hao.metal-framebuffer", "draw"); }
        if ([seen containsObject:why]) return;
        [seen addObject:why];
    }
    os_log_error(log, "framebuffer input: draw not encoded: %{public}@", why);
}
static void hook(Class c, SEL selector, id block) {
    Method method = class_getInstanceMethod(c, selector);
    if (!method) fail(NSStringFromSelector(selector));
    class_replaceMethod(c, selector, imp_implementationWithBlock(block), method_getTypeEncoding(method));
}
static void keepBytes(FBState *state, BOOL vertex, const void *bytes, NSUInteger length, NSUInteger slot) {
    if (!state || slot >= FBBufferSlots) return;
    FBBuffer *b = &state->buffers[vertex][slot];
    if (length > b->capacity) {
        void *grown = realloc(b->bytes, length);
        if (!grown) fail(@"Out of memory for inline shader bytes");
        b->bytes = grown; b->capacity = length;
    }
    if (length) memcpy(b->bytes, bytes, length);
    if (b->buffer) { CFRelease(b->buffer); b->buffer = NULL; }
    b->offset = 0; b->length = length; b->inlineBytes = YES; state->bufferMask[vertex] |= 1u << slot;
}
static void record(id pipeline, MTLRenderPipelineReflection *reflection) {
    if (!pipeline) return;
    NSMutableArray *bindings = [NSMutableArray new];
    for (MTLArgument *arg in reflection.fragmentArguments) {
        if (!arg.active || arg.type != MTLArgumentTypeTexture || ![arg.name hasPrefix:@"__fbcompat_fb_attachment_"]) continue;
        NSString *number = [arg.name substringFromIndex:@"__fbcompat_fb_attachment_".length];
        NSScanner *scan = [NSScanner scannerWithString:number]; NSInteger attachment = -1;
        if (![scan scanInteger:&attachment] || !scan.atEnd || attachment < 0 || attachment > 7)
            fail(@"Invalid lowered attachment metadata");
        [bindings addObject:@{@"slot":@(arg.index), @"attachment":@(attachment), @"type":@(arg.textureType)}];
    }
    NSInteger vertex=-1,fragment=-1;
    for(MTLArgument *arg in reflection.vertexArguments)if(arg.active && arg.type==MTLArgumentTypeBuffer && [arg.name isEqual:@"__fbcompat_fb_draw"])vertex=arg.index;
    for(MTLArgument *arg in reflection.fragmentArguments)if(arg.active && arg.type==MTLArgumentTypeBuffer && [arg.name isEqual:@"__fbcompat_fb_draw"])fragment=arg.index;
    if (!bindings.count && vertex < 0 && fragment < 0) return;   // not lowered: nothing to look up at each bind
    FBPipeline *info = [FBPipeline new]; info->bindings = bindings; info->vertex = vertex; info->fragment = fragment;
    objc_setAssociatedObject(pipeline, &pipelineKey, info, OBJC_ASSOCIATION_RETAIN_NONATOMIC);
}
static NSUInteger width(MTLPrimitiveType type) {
    switch (type) {
        case MTLPrimitiveTypePoint: return 1;
        case MTLPrimitiveTypeLine: return 2;
        case MTLPrimitiveTypeTriangle: return 3;
        case MTLPrimitiveTypeLineStrip: return 2;
        case MTLPrimitiveTypeTriangleStrip: return 3;
        default: fail(@"Strip topology requires preserving winding and primitive identity"); return 0;
    }
}
static BOOL strip(MTLPrimitiveType type) {return type==MTLPrimitiveTypeLineStrip || type==MTLPrimitiveTypeTriangleStrip;}
static NSUInteger primitiveCount(MTLPrimitiveType type,NSUInteger count) {
    NSUInteger size=width(type);return strip(type)?(count<size?0:count-size+1):count/size;
}
static void prepare(id<MTLRenderCommandEncoder> encoder, FBState *state,NSInteger vertex,NSUInteger instance,NSUInteger primitive) {
    if (!state->tracked) fail(@"Framebuffer pipeline has no tracked render pass");
    if (state->layers > 1) fail(@"Layered framebuffer input requires layer-aware lowering");
    if (!state->views) { state->views = [NSMutableDictionary new]; state->resources = [NSMutableArray new]; }
    // The command buffer can be unretained and the encoder can die before commit: keep
    // generated views and the pass attachments until the GPU has finished.
    id<MTLCommandBuffer> command = state->command;
    if (command) {
        state->command = nil;   // once per pass, and the handler must not keep its own command buffer alive
        [command addCompletedHandler:^(id<MTLCommandBuffer> finished){(void)finished;(void)state->resources;}];
    }
    for (NSDictionary *binding in state->bindings) {
        NSUInteger slot = [binding[@"slot"] unsignedIntegerValue], index = [binding[@"attachment"] unsignedIntegerValue];
        FBSubresource sub = state->subresources[index];
        id<MTLTexture> made = state->views[@(slot)], texture = made ?: state->attachments[index];
        if (!texture) fail(@"Framebuffer input attachment is absent");
        if (sub.depthPlane) fail(@"3D attachment depth-plane views require a separate lowering");
        if (!made && (sub.level || sub.slice || texture.textureType == MTLTextureType2DArray || texture.textureType == MTLTextureTypeCube)) {
            texture = [texture newTextureViewWithPixelFormat:texture.pixelFormat
                textureType:(MTLTextureType)[binding[@"type"] unsignedIntegerValue]
                levels:NSMakeRange(sub.level, 1) slices:NSMakeRange(sub.slice, 1)];
            if (!texture) fail(@"Cannot make framebuffer subresource view");
        }
        if (texture.textureType != [binding[@"type"] unsignedIntegerValue]) fail(@"Framebuffer texture type differs from shader lowering");
        if (!made) {state->views[@(slot)]=texture;[state->resources addObject:texture];}
        [encoder setFragmentTexture:texture atIndex:slot];
        if (slot < FBTextureSlots) state->overridden[slot / 64] |= 1ull << (slot % 64);
    }
    uint32_t draw[4]={(uint32_t)vertex,(uint32_t)instance,(uint32_t)primitive,0};
    if(state->vertexDrawSlot>=0)[encoder setVertexBytes:draw length:sizeof(draw) atIndex:state->vertexDrawSlot];
    if(state->fragmentDrawSlot>=0)[encoder setFragmentBytes:draw length:sizeof(draw) atIndex:state->fragmentDrawSlot];
    [encoder textureBarrier];
}
static void restoreBuffer(id<MTLRenderCommandEncoder> e,FBState *state,BOOL vertex,NSInteger slot) {
    if(slot<0 || slot>=FBBufferSlots)return;FBBuffer *b=&state->buffers[vertex][slot];
    if(b->inlineBytes) {
        if(vertex)[e setVertexBytes:b->bytes length:b->length atIndex:slot];else [e setFragmentBytes:b->bytes length:b->length atIndex:slot];
    } else {
        id buffer=(__bridge id)b->buffer;
        if(vertex)[e setVertexBuffer:buffer offset:b->offset atIndex:slot];else [e setFragmentBuffer:buffer offset:b->offset atIndex:slot];
    }
}
static void bufferHooks(Class c,BOOL vertex) {
    NSString *stage=vertex?@"Vertex":@"Fragment";
    SEL s=NSSelectorFromString([NSString stringWithFormat:@"set%@Buffer:offset:atIndex:",stage]);IMP p=class_getMethodImplementation(c,s);
    hook(c,s,^(id e,id buffer,NSUInteger offset,NSUInteger index) {
        FBState *state=objc_getAssociatedObject(e,&encoderKey);
        if(state && !state->busy)keepBuffer(state,vertex,buffer,offset,index);
        ((void(*)(id,SEL,id,NSUInteger,NSUInteger))p)(e,s,buffer,offset,index);
    });
    s=NSSelectorFromString([NSString stringWithFormat:@"set%@Bytes:length:atIndex:",stage]);p=class_getMethodImplementation(c,s);
    hook(c,s,^(id e,const void *bytes,NSUInteger length,NSUInteger index) {
        FBState *state=objc_getAssociatedObject(e,&encoderKey);
        if(state && !state->busy)keepBytes(state,vertex,bytes,length,index);
        ((void(*)(id,SEL,const void *,NSUInteger,NSUInteger))p)(e,s,bytes,length,index);
    });
    s=NSSelectorFromString([NSString stringWithFormat:@"set%@Buffers:offsets:withRange:",stage]);p=class_getMethodImplementation(c,s);
    hook(c,s,^(id e,const id<MTLBuffer> *buffers,const NSUInteger *offsets,NSRange range) {
        FBState *state=objc_getAssociatedObject(e,&encoderKey);
        if(state && !state->busy)for(NSUInteger i=0;i<range.length;++i)keepBuffer(state,vertex,buffers[i],offsets[i],range.location+i);
        ((void(*)(id,SEL,const id *,const NSUInteger *,NSRange))p)(e,s,buffers,offsets,range);
    });
    s=NSSelectorFromString([NSString stringWithFormat:@"set%@BufferOffset:atIndex:",stage]);p=class_getMethodImplementation(c,s);
    hook(c,s,^(id e,NSUInteger offset,NSUInteger index) {
        FBState *state=objc_getAssociatedObject(e,&encoderKey);
        if(state && !state->busy && index<FBBufferSlots)keepBuffer(state,vertex,(__bridge id)state->buffers[vertex][index].buffer,offset,index);
        ((void(*)(id,SEL,NSUInteger,NSUInteger))p)(e,s,offset,index);
    });
}
static BOOL lowered(FBState *state) {return state && !state->busy && state->bindings.count;}
static void encoderHooks(Class c) { @synchronized(FBState.class) {
    if (objc_getAssociatedObject(c, &hooksKey)) return;
    objc_setAssociatedObject(c, &hooksKey, @YES, OBJC_ASSOCIATION_RETAIN_NONATOMIC);
    bufferHooks(c,YES);bufferHooks(c,NO);
    SEL s = @selector(setFragmentTexture:atIndex:); IMP p = class_getMethodImplementation(c, s);
    hook(c,s,^(id e,id texture,NSUInteger index) {
        FBState *state = objc_getAssociatedObject(e,&encoderKey);
        if (state && !state->busy) keepTexture(state,texture,index);
        ((void(*)(id,SEL,id,NSUInteger))p)(e,s,texture,index);
    });
    s=@selector(setFrontFacingWinding:);p=class_getMethodImplementation(c,s);
    hook(c,s,^(id e,MTLWinding winding) {
        FBState *state=objc_getAssociatedObject(e,&encoderKey);if(state && !state->busy)state->winding=winding;
        ((void(*)(id,SEL,MTLWinding))p)(e,s,winding);
    });
    s = @selector(setFragmentTextures:withRange:); p = class_getMethodImplementation(c,s);
    hook(c,s,^(id e,const id<MTLTexture> *textures,NSRange range) {
        FBState *state = objc_getAssociatedObject(e,&encoderKey);
        if (state && !state->busy) for (NSUInteger i=0;i<range.length;++i) keepTexture(state,textures[i],range.location+i);
        ((void(*)(id,SEL,const id *,NSRange))p)(e,s,textures,range);
    });
    s = @selector(setRenderPipelineState:); p = class_getMethodImplementation(c,s);
    hook(c,s,^(id<MTLRenderCommandEncoder> e,id ps) {
        FBState *state = objc_getAssociatedObject(e,&encoderKey);
        if(!state){((void(*)(id,SEL,id))p)(e,s,ps);return;}
        if (state->bindings || state->vertexDrawSlot >= 0 || state->fragmentDrawSlot >= 0) {   // leaving a lowered pipeline
            state->busy = YES;
            @try {
                for (int w = 0; w < 2; ++w) for (uint64_t m = state->overridden[w]; m; m &= m - 1) {
                    NSUInteger slot = w * 64 + __builtin_ctzll(m);
                    [e setFragmentTexture:(__bridge id)state->textures[slot] atIndex:slot];
                }
                restoreBuffer(e,state,YES,state->vertexDrawSlot);restoreBuffer(e,state,NO,state->fragmentDrawSlot);
            }
            @finally { state->busy = NO; }
            state->overridden[0] = state->overridden[1] = 0; [state->views removeAllObjects];
        }
        FBPipeline *info=objc_getAssociatedObject(ps,&pipelineKey);
        state->bindings=info?info->bindings:nil;state->vertexDrawSlot=info?info->vertex:-1;state->fragmentDrawSlot=info?info->fragment:-1;
        ((void(*)(id,SEL,id))p)(e,s,ps);
    });
    SEL direct = @selector(drawPrimitives:vertexStart:vertexCount:instanceCount:baseInstance:);
    IMP directIMP = class_getMethodImplementation(c,direct);
    void (^drawDirect)(id,MTLPrimitiveType,NSUInteger,NSUInteger,NSUInteger,NSUInteger) =
        ^(id e,MTLPrimitiveType type,NSUInteger start,NSUInteger count,NSUInteger instances,NSUInteger base) {
        FBState *state = objc_getAssociatedObject(e,&encoderKey);
        if (!lowered(state)) {
            ((void(*)(id,SEL,NSUInteger,NSUInteger,NSUInteger,NSUInteger,NSUInteger))directIMP)(e,direct,type,start,count,instances,base); return;
        }
        NSUInteger size = width(type);
        state->busy = YES;
        @try {
            for (NSUInteger instance=0;instance<instances;++instance)
                for (NSUInteger primitive=0;primitive<primitiveCount(type,count);++primitive) {
                    prepare(e,state,start,base,primitive);
                    if(type==MTLPrimitiveTypeTriangleStrip)[e setFrontFacingWinding:state->winding^(primitive&1)];
                    ((void(*)(id,SEL,NSUInteger,NSUInteger,NSUInteger,NSUInteger,NSUInteger))directIMP)(e,direct,type,start+primitive*(strip(type)?1:size),size,1,base+instance);
                }
        } @catch (NSException *x) {
            if (![x.name isEqualToString:FBUnsupported]) @throw;
            refused(x.reason);
        } @finally { if(type==MTLPrimitiveTypeTriangleStrip)[e setFrontFacingWinding:state->winding];state->busy = NO; }
    };
    hook(c,direct,^(id e,NSUInteger a,NSUInteger b,NSUInteger n,NSUInteger i,NSUInteger base){drawDirect(e,a,b,n,i,base);});
    s=@selector(drawPrimitives:vertexStart:vertexCount:instanceCount:); p=class_getMethodImplementation(c,s);
    hook(c,s,^(id e,NSUInteger a,NSUInteger b,NSUInteger n,NSUInteger i){
        FBState *state=objc_getAssociatedObject(e,&encoderKey);
        if (lowered(state)) drawDirect(e,a,b,n,i,0);
        else ((void(*)(id,SEL,NSUInteger,NSUInteger,NSUInteger,NSUInteger))p)(e,s,a,b,n,i);
    });
    s=@selector(drawPrimitives:vertexStart:vertexCount:); p=class_getMethodImplementation(c,s);
    hook(c,s,^(id e,NSUInteger a,NSUInteger b,NSUInteger n){
        FBState *state=objc_getAssociatedObject(e,&encoderKey);
        if (lowered(state)) drawDirect(e,a,b,n,1,0);
        else ((void(*)(id,SEL,NSUInteger,NSUInteger,NSUInteger))p)(e,s,a,b,n);
    });
    SEL indexed=@selector(drawIndexedPrimitives:indexCount:indexType:indexBuffer:indexBufferOffset:instanceCount:baseVertex:baseInstance:);
    IMP indexedIMP=class_getMethodImplementation(c,indexed);
    void (^drawIndexed)(id,MTLPrimitiveType,NSUInteger,MTLIndexType,id,NSUInteger,NSUInteger,NSInteger,NSUInteger)=
        ^(id e,MTLPrimitiveType type,NSUInteger count,MTLIndexType it,id buffer,NSUInteger offset,NSUInteger instances,NSInteger vertex,NSUInteger base) {
        FBState *state=objc_getAssociatedObject(e,&encoderKey);
        if (!lowered(state)) {
            ((void(*)(id,SEL,NSUInteger,NSUInteger,NSUInteger,id,NSUInteger,NSUInteger,NSInteger,NSUInteger))indexedIMP)(e,indexed,type,count,it,buffer,offset,instances,vertex,base); return;
        }
        NSUInteger size=width(type),stride=it==MTLIndexTypeUInt16?2:4;
        state->busy=YES;
        @try {
            for(NSUInteger instance=0;instance<instances;++instance)
                for(NSUInteger primitive=0;primitive<primitiveCount(type,count);++primitive) {
                    prepare(e,state,vertex,base,primitive);
                    if(type==MTLPrimitiveTypeTriangleStrip)[e setFrontFacingWinding:state->winding^(primitive&1)];
                    ((void(*)(id,SEL,NSUInteger,NSUInteger,NSUInteger,id,NSUInteger,NSUInteger,NSInteger,NSUInteger))indexedIMP)(e,indexed,type,size,it,buffer,offset+primitive*(strip(type)?1:size)*stride,1,vertex,base+instance);
                }
        } @catch (NSException *x) {
            if (![x.name isEqualToString:FBUnsupported]) @throw;
            refused(x.reason);
        } @finally {if(type==MTLPrimitiveTypeTriangleStrip)[e setFrontFacingWinding:state->winding];state->busy=NO;}
    };
    hook(c,indexed,^(id e,NSUInteger a,NSUInteger n,NSUInteger t,id b,NSUInteger o,NSUInteger i,NSInteger v,NSUInteger base){drawIndexed(e,a,n,t,b,o,i,v,base);});
    s=@selector(drawIndexedPrimitives:indexCount:indexType:indexBuffer:indexBufferOffset:instanceCount:);p=class_getMethodImplementation(c,s);
    hook(c,s,^(id e,NSUInteger a,NSUInteger n,NSUInteger t,id b,NSUInteger o,NSUInteger i){
        FBState *state=objc_getAssociatedObject(e,&encoderKey);
        if(lowered(state))drawIndexed(e,a,n,t,b,o,i,0,0);
        else ((void(*)(id,SEL,NSUInteger,NSUInteger,NSUInteger,id,NSUInteger,NSUInteger))p)(e,s,a,n,t,b,o,i);
    });
    s=@selector(drawIndexedPrimitives:indexCount:indexType:indexBuffer:indexBufferOffset:);p=class_getMethodImplementation(c,s);
    hook(c,s,^(id e,NSUInteger a,NSUInteger n,NSUInteger t,id b,NSUInteger o){
        FBState *state=objc_getAssociatedObject(e,&encoderKey);
        if(lowered(state))drawIndexed(e,a,n,t,b,o,1,0,0);
        else ((void(*)(id,SEL,NSUInteger,NSUInteger,NSUInteger,id,NSUInteger))p)(e,s,a,n,t,b,o);
    });
    // Do not silently execute a lowered shader with unbound attachments.
    s=@selector(drawPrimitives:indirectBuffer:indirectBufferOffset:);p=class_getMethodImplementation(c,s);
    hook(c,s,^(id e,NSUInteger a,id b,NSUInteger o){
        FBState *state=objc_getAssociatedObject(e,&encoderKey);
        if(state && state->bindings.count){refused(@"Indirect draws need GPU-side primitive expansion");return;}
        ((void(*)(id,SEL,NSUInteger,id,NSUInteger))p)(e,s,a,b,o);
    });
    s=@selector(drawIndexedPrimitives:indexType:indexBuffer:indexBufferOffset:indirectBuffer:indirectBufferOffset:);p=class_getMethodImplementation(c,s);
    hook(c,s,^(id e,NSUInteger a,NSUInteger t,id b,NSUInteger o,id indirect,NSUInteger io){
        FBState *state=objc_getAssociatedObject(e,&encoderKey);
        if(state && state->bindings.count){refused(@"Indirect indexed draws need GPU-side primitive expansion");return;}
        ((void(*)(id,SEL,NSUInteger,NSUInteger,id,NSUInteger,id,NSUInteger))p)(e,s,a,t,b,o,indirect,io);
    });
}}

// The descriptor is the client's to change after this: take what a lowered draw may need, not a copy of it.
static void keepPass(FBState *state,MTLRenderPassDescriptor *desc) {
    if(!desc)return;
    state->tracked=YES;state->layers=desc.renderTargetArrayLength;
    MTLRenderPassColorAttachmentDescriptorArray *colors=desc.colorAttachments;
    for(NSUInteger i=0;i<FBAttachments;++i) {
        MTLRenderPassColorAttachmentDescriptor *a=colors[i];id<MTLTexture> texture=a.texture;if(!texture)continue;
        state->attachments[i]=texture;state->subresources[i]=(FBSubresource){a.level,a.slice,a.depthPlane};
    }
}
static FBState *trackEncoder(id e,MTLRenderPassDescriptor *desc,id<MTLCommandBuffer> command) {
    if(!e)return nil;
    static _Atomic(void *) hooked;   // the class of the last encoder: nearly always this one's too
    Class c=object_getClass(e);if(atomic_load(&hooked)!=(__bridge void *)c){encoderHooks(c);atomic_store(&hooked,(__bridge void *)c);}
    FBState *state=[FBState new];keepPass(state,desc);state->command=command;
    objc_setAssociatedObject(e,&encoderKey,state,OBJC_ASSOCIATION_RETAIN_NONATOMIC);return state;
}
static void parallelHooks(Class c) { @synchronized(FBState.class) {
    if(objc_getAssociatedObject(c,&parallelHooksKey))return;
    objc_setAssociatedObject(c,&parallelHooksKey,@YES,OBJC_ASSOCIATION_RETAIN_NONATOMIC);
    SEL selector=@selector(renderCommandEncoder);IMP original=class_getMethodImplementation(c,selector);
    hook(c,selector,^id(id parent) {
        id e=((id(*)(id,SEL))original)(parent,selector);if(!e)return nil;
        NSDictionary *context=objc_getAssociatedObject(parent,&parallelKey);
        FBState *state=trackEncoder(e,context[@"pass"],nil);NSMutableArray *lifetime=context[@"lifetime"];
        @synchronized(lifetime){[lifetime addObject:state];}return e;
    });
}}

static void commandHooks(Class c) { @synchronized(FBState.class) {
    if(!c || objc_getAssociatedObject(c,&commandHooksKey))return;
    objc_setAssociatedObject(c,&commandHooksKey,@YES,OBJC_ASSOCIATION_RETAIN_NONATOMIC);
    SEL s=@selector(renderCommandEncoderWithDescriptor:);IMP p=class_getMethodImplementation(c,s);
    hook(c,s,^id(id command,MTLRenderPassDescriptor *desc){
        id e=((id(*)(id,SEL,id))p)(command,s,desc);if(!e)return nil;
        trackEncoder(e,desc,command);
        return e;
    });
    s=@selector(parallelRenderCommandEncoderWithDescriptor:);p=class_getMethodImplementation(c,s);
    hook(c,s,^id(id command,MTLRenderPassDescriptor *desc) {
        id parent=((id(*)(id,SEL,id))p)(command,s,desc);if(!parent)return nil;
        parallelHooks(object_getClass(parent));NSMutableArray *lifetime=[NSMutableArray new];
        objc_setAssociatedObject(parent,&parallelKey,@{@"pass":[desc copy],@"lifetime":lifetime},OBJC_ASSOCIATION_RETAIN_NONATOMIC);
        [command addCompletedHandler:^(id<MTLCommandBuffer> finished){(void)finished;(void)lifetime.count;}];return parent;
    });
}}

static void queueHooks(Class c) { @synchronized(FBState.class) {
    if(!c || objc_getAssociatedObject(c,&queueHooksKey))return;
    objc_setAssociatedObject(c,&queueHooksKey,@YES,OBJC_ASSOCIATION_RETAIN_NONATOMIC);
    for(NSString *name in @[@"commandBuffer",@"commandBufferWithUnretainedReferences"]) {
        SEL selector=NSSelectorFromString(name);IMP original=class_getMethodImplementation(c,selector);
        hook(c,selector,^id(id queue){id cb=((id(*)(id,SEL))original)(queue,selector);if(cb)commandHooks(object_getClass(cb));return cb;});
    }
    SEL selector=@selector(commandBufferWithDescriptor:);
    if(class_getInstanceMethod(c,selector)) {
        IMP original=class_getMethodImplementation(c,selector);
        hook(c,selector,^id(id queue,id desc){id cb=((id(*)(id,SEL,id))original)(queue,selector,desc);if(cb)commandHooks(object_getClass(cb));return cb;});
    }
}}
static void deviceHooks(Class c) { @synchronized(FBState.class) {
    if(!c || objc_getAssociatedObject(c,&deviceHooksKey))return;
    objc_setAssociatedObject(c,&deviceHooksKey,@YES,OBJC_ASSOCIATION_RETAIN_NONATOMIC);
    SEL options=@selector(newRenderPipelineStateWithDescriptor:options:reflection:error:);
    IMP optionsIMP=class_getMethodImplementation(c,options);
    id (^create)(id,id,NSUInteger,id *,NSError **)=^id(id d,id desc,NSUInteger flags,id *reflection,NSError **error){
        MTLRenderPipelineDescriptor *lowered=[desc copy];
        lowered.fragmentFunction=FBFramebufferFunction(lowered.fragmentFunction,lowered.rasterSampleCount,error);
        if([desc fragmentFunction] && !lowered.fragmentFunction)return nil;
        if(lowered.fragmentFunction!=[desc fragmentFunction]) {
            lowered.vertexFunction=FBFramebufferVertexFunction(lowered.vertexFunction,error);
            if([desc vertexFunction] && !lowered.vertexFunction)return nil;
        }
        MTLRenderPipelineReflection *internal=nil;
        id ps=((FBNewPipeline)optionsIMP)(d,options,lowered,flags|MTLPipelineOptionArgumentInfo,&internal,error);
        record(ps,internal);if(reflection)*reflection=internal;return ps;
    };
    hook(c,options,^id(id d,id desc,NSUInteger flags,id *reflection,NSError **error) __attribute__((ns_returns_retained)) {return create(d,desc,flags,reflection,error);});
    SEL s=@selector(newRenderPipelineStateWithDescriptor:error:);
    hook(c,s,^id(id d,id desc,NSError **error) __attribute__((ns_returns_retained)) {return create(d,desc,0,NULL,error);});
    s=@selector(newRenderPipelineStateWithDescriptor:completionHandler:);
    hook(c,s,^(id d,MTLRenderPipelineDescriptor *desc,void (^completion)(id,NSError *)) {
        MTLRenderPipelineDescriptor *copy=[desc copy];
        dispatch_async(dispatch_get_global_queue(QOS_CLASS_DEFAULT,0),^{
            NSError *error=nil;id ps=create(d,copy,0,NULL,&error);completion(ps,error);
        });
    });
    s=@selector(newRenderPipelineStateWithDescriptor:options:completionHandler:);
    hook(c,s,^(id d,MTLRenderPipelineDescriptor *desc,NSUInteger flags,void (^completion)(id,id,NSError *)) {
        MTLRenderPipelineDescriptor *copy=[desc copy];
        dispatch_async(dispatch_get_global_queue(QOS_CLASS_DEFAULT,0),^{
            NSError *error=nil;id reflection=nil;id ps=create(d,copy,flags,&reflection,&error);completion(ps,reflection,error);
        });
    });

    s=@selector(newCommandQueue);IMP p=class_getMethodImplementation(c,s);
    hook(c,s,^id(id device) __attribute__((ns_returns_retained)) {id queue=((FBNewQueue)p)(device,s);if(queue)queueHooks(object_getClass(queue));return queue;});
    s=@selector(newCommandQueueWithMaxCommandBufferCount:);p=class_getMethodImplementation(c,s);
    hook(c,s,^id(id device,NSUInteger count) __attribute__((ns_returns_retained)) {id queue=((FBNewQueueCount)p)(device,s,count);if(queue)queueHooks(object_getClass(queue));return queue;});
}}
__attribute__((constructor)) static void install(void) { @autoreleasepool {
#if FB_SYSTEM
    // Loaded as a dependency of this legacy driver. Do not create a device from
    // its loader: queues and command buffers are attached when clients make them.
    deviceHooks(NSClassFromString(@"MTLIGAccelDevice"));
#else
    if(!getenv("METAL_FRAMEBUFFER_PROBE"))return;
    id<MTLDevice> device=MTLCreateSystemDefaultDevice();if(device)deviceHooks(object_getClass(device));
#endif
}}
