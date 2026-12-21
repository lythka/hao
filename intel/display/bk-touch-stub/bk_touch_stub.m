#import <Foundation/Foundation.h>
#import <objc/runtime.h>
#import <os/log.h>
#include <stdlib.h>
#include <string.h>

@protocol D27BSListenerConfig <NSObject>
- (void)setDomain:(NSString *)domain;
- (void)setService:(NSString *)service;
- (void)setDelegate:(id)delegate;
@end

@protocol D27BSListener <NSObject>
+ (id)listenerWithConfigurator:(void (^)(id<D27BSListenerConfig>))cfg;
- (void)activate;
@end

@protocol D27BSConnConfig <NSObject>
- (void)setServiceQuality:(id)quality;
- (void)setInterface:(id)iface;
- (void)setInterfaceTarget:(id)target;
- (void)setTargetQueue:(dispatch_queue_t)queue;
- (void)setQueue:(dispatch_queue_t)queue;
- (void)setInvalidationHandler:(void (^)(id conn))handler;
@end

@protocol D27BSConnection <NSObject>
- (void)configureConnection:(void (^)(id<D27BSConnConfig>))cfg;
- (void)activate;
@end

@protocol D27BSObjCProtocol <NSObject>
+ (id)protocolForProtocol:(Protocol *)protocol;
@end

@protocol D27BSServiceQuality <NSObject>
+ (id)userInteractive;
@end

@protocol D27BSServiceInterface <NSObject>
+ (id)interfaceWithIdentifier:(NSString *)ident;
- (void)setServer:(id)proto;
- (void)setClient:(id)proto;
- (void)setClientMessagingExpectation:(NSInteger)exp;
@end

@interface D27TouchDeliveryStub : NSObject
@property (nonatomic, strong) dispatch_queue_t queue;
@property (nonatomic, strong) NSMutableSet *activeConns;
@property (nonatomic, strong) id interfaceObj;
@property (nonatomic, strong) id qualityObj;
@property (nonatomic, strong) os_log_t logObj;
@end

@implementation D27TouchDeliveryStub

- (oneway void)addBackgroundObserver:(id)observer {
  // Keep client ExtensionKit panes connected cleanly.
}

- (oneway void)removeBackgroundObserver:(id)observer {
  // No-op.
}

- (void)listener:(id)listener
    didReceiveConnection:(id)connection
             withContext:(id)context {
  @try {
    __weak typeof(self) weakSelf = self;
    void (^cfgBlock)(id<D27BSConnConfig>) = ^(id<D27BSConnConfig> cfg) {
      __strong typeof(self) s = weakSelf;
      if (!s) return;
      if (s.qualityObj &&
          [cfg respondsToSelector:@selector(setServiceQuality:)]) {
        [cfg setServiceQuality:s.qualityObj];
      }
      if ([cfg respondsToSelector:@selector(setInterface:)]) {
        [cfg setInterface:s.interfaceObj];
      }
      if ([cfg respondsToSelector:@selector(setInterfaceTarget:)]) {
        [cfg setInterfaceTarget:s];
      }
      if ([cfg respondsToSelector:@selector(setTargetQueue:)]) {
        [cfg setTargetQueue:s.queue];
      } else if ([cfg respondsToSelector:@selector(setQueue:)]) {
        [cfg setQueue:s.queue];
      }
      if ([cfg respondsToSelector:@selector(setInvalidationHandler:)]) {
        [cfg setInvalidationHandler:^(id conn) {
          __strong typeof(self) ss = weakSelf;
          if (!ss) return;
          dispatch_async(ss.queue, ^{
            [ss.activeConns removeObject:conn];
          });
        }];
      }
    };
    [(id<D27BSConnection>)connection configureConnection:cfgBlock];
    dispatch_async(self.queue, ^{
      [self.activeConns addObject:connection];
    });
    [(id<D27BSConnection>)connection activate];
    os_log(self.logObj, "d27-bk-stub: accepted client connection");
  } @catch (NSException *ex) {
    os_log_error(self.logObj, "d27-bk-stub: conn exception %{public}@", ex);
  }
}

@end

static D27TouchDeliveryStub *gStub = nil;
static id gListener = nil;

static void d27_try_activate(dispatch_queue_t q, int attempt) {
  os_log_t log = os_log_create("com.d27.shim", "BKTouchDelivery");
  @try {
    Class ListenerCls = NSClassFromString(@"BSServiceConnectionListener");
    Class MutIfaceCls = NSClassFromString(@"BSMutableServiceInterface");
    Class ObjCProtoCls = NSClassFromString(@"BSObjCProtocol");
    Class QualityCls = NSClassFromString(@"BSServiceQuality");
    Protocol *srvProto =
        objc_getProtocol("BKSTouchDeliveryObservationService_IPC");
    Protocol *cliProto =
        objc_getProtocol("BKSTouchDeliveryObserving_IPC");

    if (!ListenerCls || !MutIfaceCls || !ObjCProtoCls ||
        !QualityCls || !srvProto || !cliProto) {
      if (attempt < 15) {
        dispatch_after(
            dispatch_time(DISPATCH_TIME_NOW, (int64_t)(1 * NSEC_PER_SEC)),
            q, ^{ d27_try_activate(q, attempt + 1); });
      } else {
        os_log_error(log, "d27-bk-stub: missing runtime classes/protocols");
      }
      return;
    }

    class_addProtocol([D27TouchDeliveryStub class], srvProto);
    Protocol *delProto =
        objc_getProtocol("BSServiceConnectionListenerDelegate");
    if (delProto) {
      class_addProtocol([D27TouchDeliveryStub class], delProto);
    }

    id bsSrv = [(Class<D27BSObjCProtocol>)ObjCProtoCls
                protocolForProtocol:srvProto];
    id bsCli = [(Class<D27BSObjCProtocol>)ObjCProtoCls
                protocolForProtocol:cliProto];
    id<D27BSServiceInterface> iface =
        [(Class<D27BSServiceInterface>)MutIfaceCls
         interfaceWithIdentifier:@"BKTouchDeliveryObservation"];
    [iface setServer:bsSrv];
    [iface setClient:bsCli];
    [iface setClientMessagingExpectation:1];

    gStub = [D27TouchDeliveryStub new];
    gStub.queue = q;
    gStub.activeConns = [NSMutableSet set];
    gStub.interfaceObj = iface;
    gStub.qualityObj = [(Class<D27BSServiceQuality>)QualityCls userInteractive];
    gStub.logObj = log;

    void (^lstBlock)(id<D27BSListenerConfig>) =
        ^(id<D27BSListenerConfig> cfg) {
      [cfg setDomain:@"BKSHIDServices"];
      [cfg setService:@"BKTouchDeliveryObservation"];
      [cfg setDelegate:gStub];
    };
    gListener = [(Class<D27BSListener>)ListenerCls
                 listenerWithConfigurator:lstBlock];
    [(id<D27BSListener>)gListener activate];
    os_log(log, "d27-bk-stub: listener activated (attempt %d)", attempt);
  } @catch (NSException *ex) {
    os_log_error(log, "d27-bk-stub: attempt %d failed: %{public}@",
                 attempt, ex);
    if (attempt < 15) {
      dispatch_after(
          dispatch_time(DISPATCH_TIME_NOW, (int64_t)(1 * NSEC_PER_SEC)),
          q, ^{ d27_try_activate(q, attempt + 1); });
    }
  }
}

__attribute__((constructor))
static void d27_init_bk_touch_stub(void) {
  const char *prog = getprogname();
  if (!prog || strcmp(prog, "WindowServer") != 0) return;

  dispatch_queue_t q = dispatch_queue_create(
      "com.d27.bk.touchdelivery.stub", DISPATCH_QUEUE_SERIAL);
  dispatch_after(
      dispatch_time(DISPATCH_TIME_NOW, (int64_t)(2 * NSEC_PER_SEC)),
      q, ^{ d27_try_activate(q, 1); });
}