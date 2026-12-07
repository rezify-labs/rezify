#import "RezifyModule.h"

#if __has_include(<RezifyReactNative/RezifyReactNative-Swift.h>)
#import <RezifyReactNative/RezifyReactNative-Swift.h>
#else
#import "RezifyReactNative-Swift.h"
#endif

// Hands the JavaScript calls to RezifyBridge (Swift), which calls the iOS SDK.
@implementation RezifyModule

RCT_EXPORT_MODULE(Rezify)

static void (^Rejecter(RCTPromiseRejectBlock reject))(NSString *, NSString *, NSDictionary *) {
  return ^(NSString *code, NSString *message, NSDictionary *info) {
    reject(code, message, [NSError errorWithDomain:@"Rezify" code:0 userInfo:info]);
  };
}

- (void)start:(NSString *)appKey baseUrl:(NSString *)baseUrl resolve:(RCTPromiseResolveBlock)resolve reject:(RCTPromiseRejectBlock)reject {
  [RezifyBridge start:appKey baseUrl:baseUrl resolve:resolve reject:Rejecter(reject)];
}

- (void)login:(NSString *)externalId hash:(NSString *)hash resolve:(RCTPromiseResolveBlock)resolve reject:(RCTPromiseRejectBlock)reject {
  [RezifyBridge login:externalId hash:hash resolve:resolve reject:Rejecter(reject)];
}

- (void)logout:(RCTPromiseResolveBlock)resolve reject:(RCTPromiseRejectBlock)reject {
  [RezifyBridge logout:resolve reject:Rejecter(reject)];
}

- (void)requestPermission:(RCTPromiseResolveBlock)resolve reject:(RCTPromiseRejectBlock)reject {
  [RezifyBridge requestPermission:resolve reject:Rejecter(reject)];
}

- (void)getPreferences:(RCTPromiseResolveBlock)resolve reject:(RCTPromiseRejectBlock)reject {
  [RezifyBridge getPreferences:resolve reject:Rejecter(reject)];
}

- (void)setPreferences:(NSArray *)preferences
            quietHours:(NSDictionary *)quietHours
       clearQuietHours:(BOOL)clearQuietHours
               resolve:(RCTPromiseResolveBlock)resolve
                reject:(RCTPromiseRejectBlock)reject {
  [RezifyBridge setPreferences:preferences quietHours:quietHours clearQuietHours:clearQuietHours resolve:resolve reject:Rejecter(reject)];
}

// Android only.
- (void)batteryGuidance:(RCTPromiseResolveBlock)resolve reject:(RCTPromiseRejectBlock)reject {
  resolve(nil);
}

- (void)openBatterySettings:(RCTPromiseResolveBlock)resolve reject:(RCTPromiseRejectBlock)reject {
  resolve(@NO);
}

- (void)inboxList:(NSString *)view
         pageSize:(double)pageSize
        pageToken:(NSString *)pageToken
          resolve:(RCTPromiseResolveBlock)resolve
           reject:(RCTPromiseRejectBlock)reject {
  [RezifyBridge inboxList:view pageSize:pageSize pageToken:pageToken resolve:resolve reject:Rejecter(reject)];
}

- (void)inboxUpdate:(NSArray *)ids action:(NSString *)action resolve:(RCTPromiseResolveBlock)resolve reject:(RCTPromiseRejectBlock)reject {
  [RezifyBridge inboxUpdate:ids action:action resolve:resolve reject:Rejecter(reject)];
}

- (void)inboxReadAll:(NSString *)before resolve:(RCTPromiseResolveBlock)resolve reject:(RCTPromiseRejectBlock)reject {
  [RezifyBridge inboxReadAll:before resolve:resolve reject:Rejecter(reject)];
}

- (void)inboxListen {
  __weak RezifyModule *weakSelf = self;
  [RezifyBridge inboxListen:self change:^(NSDictionary *change) {
    [weakSelf emitOnInboxChange:change];
  }];
}

- (void)inboxUnlisten {
  [RezifyBridge inboxUnlisten:self];
}

- (void)dealloc {
  [RezifyBridge inboxUnlisten:self];
}

- (std::shared_ptr<facebook::react::TurboModule>)getTurboModule:(const facebook::react::ObjCTurboModule::InitParams &)params {
  return std::make_shared<facebook::react::NativeRezifySpecJSI>(params);
}

@end
