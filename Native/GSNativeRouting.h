#pragma once
#import <UIKit/UIKit.h>
#import <Photos/Photos.h>
FOUNDATION_EXPORT BOOL GSIsGooglePhotos(void);
FOUNDATION_EXPORT void GSInstallNativeRouting(void);
FOUNDATION_EXPORT BOOL GSNativeRoutingAvailable(void);
FOUNDATION_EXPORT BOOL GSNativeRoutingEnabled(void);
// The switch only. The upload destination is not stored with it: it is the queue's selected
// account, which must be the account Google Photos is signed into (GSDestinationFor).
FOUNDATION_EXPORT void GSSetNativeRouting(BOOL enabled);
// selected (the queue's destination account) when it is the signed-in email, else nil.
// Email addresses are case-insensitive; Google and the queue may differ in case.
FOUNDATION_EXPORT NSString *GSDestinationFor(id selected, NSString *email);
FOUNDATION_EXPORT NSDictionary *GSNativeRoutingSnapshot(void);
