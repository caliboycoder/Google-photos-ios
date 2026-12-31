#pragma once
#import <UIKit/UIKit.h>
// The test of copying photos that exist only in Google Photos: after the sign-in to the
// account that holds them, the core lists its library and downloads a photo, a Live Photo
// and a video; this checks what is inside the files and writes a report to share.

// Starts the test with the sign-in token. NO when one is running or there is no room.
FOUNDATION_EXPORT BOOL GSSourceTestStart(NSString *token);
FOUNDATION_EXPORT void GSSourceTestStop(void);
FOUNDATION_EXPORT BOOL GSSourceTestRunning(void);
// What the running test is doing; asks the core, so off the main thread.
FOUNDATION_EXPORT NSString *GSSourceTestProgress(void);
// The last report since the app started, or nil.
FOUNDATION_EXPORT NSString *GSSourceTestReport(void);

@interface GSSourceReportController : UIViewController
@end
