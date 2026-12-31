#import "GSCopySync.h"
#import "GSExporter.h"
#import "../Native/GSKeepAwake.h"
#import "../Shared/IPCProtocol.h"
#import <Photos/Photos.h>

static const NSUInteger GSCopyChunk = 100; // The core's limit per "copy_states".
// As batch imports: each queued item is a full copy on this iPhone until uploaded.
static const NSInteger GSCopyBacklogItems = 40;
static const long long GSCopyBacklogBytes = 1LL << 30;
NSTimeInterval GSCopyPoll = 2;
// An item that could not be read (for example an iCloud download) is not tried again for
// this long, so an automatic pass does not hammer it every minute.
NSTimeInterval GSCopyRetryAfter = 15 * 60;
// A copy account with this many failed uploads gets nothing more until they are retried or
// removed: each keeps its file on this iPhone, and a revoked sign-in would fail them all.
static const NSUInteger GSCopyFailureLimit = 10;

// Wanted: a "Copy all" waiting for the automatic pass to stop.
static BOOL GSCopyRunning, GSCopyStopping, GSCopyWanted;
static NSMutableDictionary *GSCopyState;
static NSMutableDictionary<NSString *, NSNumber *> *GSCopyUnreadable; // Guarded as above.

static NSObject *GSCopyLock(void) {
    static NSObject *lock;
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        lock = [NSObject new];
    });
    return lock;
}
static BOOL GSCopyShouldStop(void) {
    @synchronized(GSCopyLock()) {
        return GSCopyStopping;
    }
}
static void GSCopySet(NSString *key, id value) {
    @synchronized(GSCopyLock()) {
        GSCopyState[key] = value;
    }
}
static void GSCopyAdd(NSString *key) {
    @synchronized(GSCopyLock()) {
        GSCopyState[key] = @([GSCopyState[key] unsignedIntegerValue] + 1);
    }
}
NSDictionary *GSCopySnapshot(void) {
    @synchronized(GSCopyLock()) {
        NSMutableDictionary *s = [GSCopyState ?: @{} mutableCopy];
        s[@"running"] = GSCopyRunning || GSCopyWanted ? @YES : @NO;
        if (GSCopyWanted)
            s[@"automatic"] = @NO;
        return s;
    }
}
void GSCopyStop(void) {
    @synchronized(GSCopyLock()) {
        GSCopyWanted = NO;
        if (GSCopyRunning)
            GSCopyStopping = YES;
    }
}
static long long GSCopyModified(PHAsset *asset) {
    NSDate *date = asset.modificationDate ?: asset.creationDate;
    return (long long)date.timeIntervalSince1970;
}
static PHFetchResult<PHAsset *> *GSCopyLibrary(NSDate *since) {
    PHFetchOptions *options = [PHFetchOptions new];
    // Newest first: what was just taken is copied before the older library.
    options.sortDescriptors = @[ [NSSortDescriptor sortDescriptorWithKey:@"creationDate"
                                                               ascending:NO] ];
    if (since)
        options.predicate = [NSPredicate
            predicateWithFormat:@"(mediaType == %d OR mediaType == %d) AND creationDate >= %@",
                                PHAssetMediaTypeImage, PHAssetMediaTypeVideo, since];
    else
        options.predicate =
            [NSPredicate predicateWithFormat:@"mediaType == %d OR mediaType == %d",
                                             PHAssetMediaTypeImage, PHAssetMediaTypeVideo];
    return [PHAsset fetchAssetsWithOptions:options];
}
// The core's answer for one chunk of assets: a string per asset, a letter per account.
static NSArray<NSString *> *GSCopyStatesFor(NSArray<PHAsset *> *assets, NSUInteger accounts) {
    NSMutableArray *items = [NSMutableArray arrayWithCapacity:assets.count];
    for (PHAsset *asset in assets)
        [items addObject:@{@"a" : asset.localIdentifier, @"m" : @(GSCopyModified(asset))}];
    NSDictionary *reply = GSRequest(@{@"op" : @"copy_states", @"copyItems" : items}, nil);
    NSArray *states = [reply isKindOfClass:NSDictionary.class] ? reply[@"states"] : nil;
    if (![states isKindOfClass:NSArray.class] || states.count != assets.count)
        return nil;
    for (id state in states)
        if (![state isKindOfClass:NSString.class] || [state length] != accounts)
            return nil; // The accounts changed; the next pass sees the new list.
    return states;
}
static NSArray<NSDictionary *> *GSCopyAccounts(NSDictionary *list) {
    NSArray *accounts = [list isKindOfClass:NSDictionary.class] ? list[@"accounts"] : nil;
    return [accounts isKindOfClass:NSArray.class] ? accounts : @[];
}
NSDictionary *GSCopyCounts(NSArray<NSDictionary *> *accounts) {
    NSUInteger n = accounts.count;
    NSMutableArray *copied = [NSMutableArray array], *waiting = [NSMutableArray array],
                   *failed = [NSMutableArray array];
    NSUInteger *c = calloc(MAX(n, (NSUInteger)1), sizeof *c),
               *w = calloc(MAX(n, (NSUInteger)1), sizeof *w),
               *f = calloc(MAX(n, (NSUInteger)1), sizeof *f);
    PHFetchResult<PHAsset *> *library = GSCopyLibrary(nil);
    BOOL ok = YES;
    for (NSUInteger start = 0; ok && n && start < library.count; start += GSCopyChunk) {
        @autoreleasepool {
            NSRange range = NSMakeRange(start, MIN(GSCopyChunk, library.count - start));
            NSArray<PHAsset *> *assets =
                [library objectsAtIndexes:[NSIndexSet indexSetWithIndexesInRange:range]];
            NSArray<NSString *> *states = GSCopyStatesFor(assets, n);
            if (!states) {
                ok = NO;
                break;
            }
            for (NSString *state in states)
                for (NSUInteger a = 0; a < n; a++) {
                    unichar letter = [state characterAtIndex:a];
                    c[a] += letter == 'c';
                    w[a] += letter == 'q';
                    f[a] += letter == 'f';
                }
        }
    }
    for (NSUInteger a = 0; a < n; a++) {
        [copied addObject:@(c[a])];
        [waiting addObject:@(w[a])];
        [failed addObject:@(f[a])];
    }
    free(c);
    free(w);
    free(f);
    return ok ? @{
        @"total" : @(library.count),
        @"copied" : copied,
        @"waiting" : waiting,
        @"failed" : failed
    }
              : nil;
}
// Whether uploads may run now: the same conditions the queue applies.
static BOOL GSCopyMayRun(void) {
    NSDictionary *summary = GSRequest(@{@"op" : @"upload_summary"}, nil);
    NSDictionary *options = GSRequest(@{@"op" : @"options"}, nil);
    NSDictionary *conditions =
        [summary isKindOfClass:NSDictionary.class] ? summary[@"conditions"] : nil;
    return options && [conditions[@"online"] boolValue] && ![options[@"paused"] boolValue] &&
           (![options[@"wifiOnly"] boolValue] || [conditions[@"wifi"] boolValue]) &&
           (![options[@"chargingOnly"] boolValue] || [conditions[@"charging"] boolValue]);
}
static BOOL GSCopyBacklogFull(void) {
    NSDictionary *backlog = GSRequest(@{@"op" : @"backlog"}, nil);
    return [backlog[@"items"] integerValue] >= GSCopyBacklogItems ||
           [backlog[@"bytes"] longLongValue] >= GSCopyBacklogBytes;
}
// Waits until the queue has room and may upload; NO when stopped.
static BOOL GSCopyWait(void) {
    while (!GSCopyShouldStop()) {
        @autoreleasepool {
            if (GSCopyMayRun() && !GSCopyBacklogFull()) {
                GSCopySet(@"waiting", @NO);
                return YES;
            }
            GSCopySet(@"waiting", @YES);
            [NSThread sleepForTimeInterval:GSCopyPoll];
        }
    }
    return NO;
}
// Exports one item once and queues it for every account that lacks it.
static void GSCopyAsset(PHAsset *asset, NSArray<NSString *> *names) {
    NSString *key =
        [NSString stringWithFormat:@"%@@%lld", asset.localIdentifier, GSCopyModified(asset)];
    @synchronized(GSCopyLock()) {
        NSNumber *failedAt = GSCopyUnreadable[key];
        if (failedAt &&
            NSProcessInfo.processInfo.systemUptime - failedAt.doubleValue < GSCopyRetryAfter) {
            GSCopyState[@"failed"] = @([GSCopyState[@"failed"] unsignedIntegerValue] + 1);
            return;
        }
    }
    NSURL *directory =
        [NSURL fileURLWithPath:[NSTemporaryDirectory()
                                   stringByAppendingPathComponent:NSUUID.UUID.UUIDString]
                   isDirectory:YES];
    NSError *error = nil;
    NSArray<NSURL *> *files = nil;
    if ([NSFileManager.defaultManager createDirectoryAtURL:directory
                               withIntermediateDirectories:YES
                                                attributes:@{
                                                    NSFilePosixPermissions : @0700
                                                }
                                                     error:&error])
        files = GSExportAsset(asset, directory, &error);
    BOOL all = files != nil, noRoom = NO;
    for (NSString *name in names) {
        if (!files || GSCopyShouldStop())
            break;
        NSError *refused = nil;
        NSString *job = GSImportFilesWithOptions(
            files, name, @"original", asset.creationDate, nil,
            @{@"copy" : @{@"a" : asset.localIdentifier, @"m" : @(GSCopyModified(asset))}},
            &refused);
        if (job)
            GSCopyAdd(@"queued");
        else {
            all = NO;
            NSString *word = refused.userInfo[@"GSCoreError"];
            if ([word isEqual:@"no_space"] || [word isEqual:@"queue_full"]) {
                GSCopySet(@"lastError", word);
                noRoom = YES;
                GSCopyStop(); // Nothing else would fit either; a later pass continues.
            }
        }
    }
    [NSFileManager.defaultManager removeItemAtURL:directory error:nil];
    // Out of room also waits: an automatic pass would otherwise export it again at once.
    if (!all && (noRoom || !GSCopyShouldStop())) {
        GSCopyAdd(@"failed");
        @synchronized(GSCopyLock()) {
            GSCopyUnreadable[key] = @(NSProcessInfo.processInfo.systemUptime);
        }
    }
}
// Failed uploads per copy account name; nil if the queue did not answer.
static NSDictionary<NSString *, NSNumber *> *GSCopyFailures(void) {
    NSDictionary *list = GSRequest(@{@"op" : @"copy_list"}, nil);
    if (!list)
        return nil;
    NSMutableDictionary *failures = [NSMutableDictionary dictionary];
    for (NSDictionary *account in GSCopyAccounts(list))
        if ([account[@"name"] isKindOfClass:NSString.class])
            failures[account[@"name"]] = account[@"failed"] ?: @0;
    return failures;
}
// The accounts among names that still take uploads. A manual pass retries what failed
// before, so only failures beyond those it started with count against an account.
static NSArray<NSString *> *GSCopyHealthy(NSArray<NSString *> *names,
                                          NSDictionary<NSString *, NSNumber *> *before) {
    NSDictionary<NSString *, NSNumber *> *now = GSCopyFailures();
    NSMutableArray<NSString *> *healthy = [NSMutableArray array];
    for (NSString *name in names) {
        if (now[name].unsignedIntegerValue < before[name].unsignedIntegerValue + GSCopyFailureLimit)
            [healthy addObject:name];
        else
            GSCopySet(@"lastError", @"copy_failing");
    }
    return healthy;
}
// automatic: items that failed or were removed stay; a manual pass tries them again.
static void GSCopyPass(NSDictionary *list, NSDate *since, BOOL automatic) {
    NSArray<NSDictionary *> *accounts = GSCopyAccounts(list);
    if (!accounts.count)
        return;
    NSMutableArray<NSString *> *names = [NSMutableArray array];
    for (NSDictionary *account in accounts)
        [names addObject:[account[@"name"] isKindOfClass:NSString.class] ? account[@"name"] : @""];
    // An automatic pass runs again and again, so its limit counts every failure.
    NSDictionary<NSString *, NSNumber *> *before = automatic ? @{} : GSCopyFailures();
    PHFetchResult<PHAsset *> *library = GSCopyLibrary(since);
    GSCopySet(@"total", @(library.count));
    for (NSUInteger start = 0; start < library.count && !GSCopyShouldStop(); start += GSCopyChunk) {
        @autoreleasepool {
            NSRange range = NSMakeRange(start, MIN(GSCopyChunk, library.count - start));
            NSArray<PHAsset *> *assets =
                [library objectsAtIndexes:[NSIndexSet indexSetWithIndexesInRange:range]];
            NSArray<NSString *> *states = GSCopyStatesFor(assets, names.count);
            if (!states) {
                GSCopySet(@"lastError", @"service_unavailable");
                return;
            }
            for (NSUInteger i = 0; i < assets.count && !GSCopyShouldStop(); i++) {
                @autoreleasepool {
                    NSMutableArray<NSString *> *missing = [NSMutableArray array];
                    for (NSUInteger a = 0; a < names.count; a++) {
                        unichar letter = [states[i] characterAtIndex:a];
                        if (letter == '.' || (!automatic && letter == 'f'))
                            [missing addObject:names[a]];
                    }
                    if (missing.count && GSCopyWait()) {
                        NSArray<NSString *> *healthy = GSCopyHealthy(missing, before);
                        if (healthy.count)
                            GSCopyAsset(assets[i], healthy);
                    }
                    GSCopyAdd(@"checked");
                }
            }
        }
    }
}
static dispatch_queue_t GSCopyQueue(void) {
    static dispatch_queue_t queue;
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        queue = dispatch_queue_create("dev.revancedphotos.copy", DISPATCH_QUEUE_SERIAL);
    });
    return queue;
}
static BOOL GSCopyBegin(BOOL automatic) {
    @synchronized(GSCopyLock()) {
        if (GSCopyRunning)
            return NO;
        GSCopyRunning = YES;
        GSCopyStopping = NO;
        GSCopyState = [@{
            @"automatic" : automatic ? @YES : @NO,
            @"checked" : @0,
            @"total" : @0,
            @"queued" : @0,
            @"failed" : @0,
            @"waiting" : @NO
        } mutableCopy];
        GSCopyUnreadable = GSCopyUnreadable ?: [NSMutableDictionary dictionary];
        if (!automatic)
            [GSCopyUnreadable removeAllObjects]; // Asked for: try everything again.
    }
    return YES;
}
static void GSCopyEnd(void) {
    @synchronized(GSCopyLock()) {
        GSCopyRunning = NO;
        GSCopyStopping = NO;
        GSCopyState[@"waiting"] = @NO;
    }
}
BOOL GSCopyStart(NSDate *since) {
    @synchronized(GSCopyLock()) {
        if (GSCopyWanted || (GSCopyRunning && ![GSCopyState[@"automatic"] boolValue]))
            return NO;
        GSCopyWanted = YES;
        if (GSCopyRunning)
            GSCopyStopping = YES; // The automatic pass; this one covers its items.
    }
    dispatch_async(GSCopyQueue(), ^{
        @autoreleasepool {
            @synchronized(GSCopyLock()) {
                // Cleared by GSCopyStop before it started.
                if (!GSCopyWanted || !GSCopyBegin(NO))
                    return;
                GSCopyWanted = NO;
            }
            // Exports leave gaps between uploads; the screen must not lock in them.
            dispatch_async(dispatch_get_main_queue(), ^{
                GSKeepAwakeHold(YES);
            });
            NSDictionary *list = GSRequest(@{@"op" : @"copy_list"}, nil);
            GSCopyPass(list, since, NO);
            GSCopyEnd();
            dispatch_async(dispatch_get_main_queue(), ^{
                GSKeepAwakeHold(NO);
            });
        }
    });
    return YES;
}
void GSCopyCheck(void) {
    static BOOL checking;
    @synchronized(GSCopyLock()) {
        if (checking || GSCopyRunning)
            return;
        checking = YES;
    }
    dispatch_async(GSCopyQueue(), ^{
        @autoreleasepool {
            NSDictionary *list = GSRequest(@{@"op" : @"copy_list"}, nil);
            long long since = [list[@"since"] longLongValue];
            if ([list[@"auto"] boolValue] && since > 0 && GSCopyAccounts(list).count &&
                GSCopyMayRun() && GSCopyBegin(YES)) {
                GSCopyPass(list, [NSDate dateWithTimeIntervalSince1970:since], YES);
                GSCopyEnd();
            }
            @synchronized(GSCopyLock()) {
                checking = NO;
            }
        }
    });
}
