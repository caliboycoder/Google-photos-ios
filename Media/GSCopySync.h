#pragma once
#import <Foundation/Foundation.h>
// Copy to other accounts: queues the originals of this iPhone's photos and videos again
// for each copy account that does not have them. The queue uploads them through the same
// Pixel profile as ordinary uploads (original quality, no account storage). The core
// remembers what was copied.

// Starts copying everything the copy accounts are missing. since limits it to items taken
// after that date (nil: the whole library). A running automatic pass stops for it; NO when
// a pass started this way is running already.
FOUNDATION_EXPORT BOOL GSCopyStart(NSDate *since);
// Stops the running pass (copies already queued keep uploading).
FOUNDATION_EXPORT void GSCopyStop(void);
// With automatic copying on, copies items taken since it was turned on. Call regularly
// while the app is open; it does nothing while a pass runs or automatic copying is off.
FOUNDATION_EXPORT void GSCopyCheck(void);
// running, automatic (BOOL), checked, total, queued, failed (NSNumber), waiting (BOOL),
// lastError (NSString: "no_space", "queue_full", "copy_failing" or "service_unavailable").
FOUNDATION_EXPORT NSDictionary *GSCopySnapshot(void);
// How much of the library each copy account has: total (items), and copied, waiting and
// failed (arrays in the order of accounts). Blocks; off main. nil if the queue did not
// answer.
FOUNDATION_EXPORT NSDictionary *GSCopyCounts(NSArray<NSDictionary *> *accounts);
