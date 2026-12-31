// Media/GSCopySync.m against a fake library, queue and exporter.
#import "../Media/GSCopySync.h"
#import "../Media/GSExporter.h"
#import "../Native/GSKeepAwake.h"
#import "../Shared/IPCProtocol.h"
#include <assert.h>
extern NSTimeInterval GSCopyPoll, GSCopyRetryAfter;

static NSArray<PHAsset *> *Library;
static NSArray<NSDictionary *> *Accounts; // {name, failed}
static BOOL Automatic, Paused, NoSpace, BacklogFull;
static long long Since;
// Letters by asset identifier, one per account; missing: all ".".
static NSDictionary<NSString *, NSString *> *States;
static NSMutableArray<NSString *> *Queued; // "asset>account", in order.
static NSMutableSet<NSString *> *Unreadable;
static NSMutableDictionary<NSString *, NSNumber *> *Failed; // Per account, as copy_list.
static BOOL FailAsTheyQueue;
static NSUInteger Exports, StateRequests, MaxChunk;
static NSInteger Holds;
static NSMutableSet<NSString *> *Directories;

@implementation PHAsset
+ (PHFetchResult *)fetchAssetsWithLocalIdentifiers:(NSArray *)identifiers options:(id)options {
    return nil;
}
+ (PHFetchResult<PHAsset *> *)fetchAssetsWithOptions:(PHFetchOptions *)options {
    NSArray *items = [[Library filteredArrayUsingPredicate:options.predicate]
        sortedArrayUsingDescriptors:options.sortDescriptors];
    PHFetchResult *result = [PHFetchResult new];
    [result setValue:items forKey:@"items"];
    return result;
}
@end
@implementation PHFetchOptions
@end
@interface PHFetchResult ()
@property (nonatomic, strong) NSArray *items;
@end
@implementation PHFetchResult
- (NSUInteger)count {
    return self.items.count;
}
- (NSArray *)objectsAtIndexes:(NSIndexSet *)indexes {
    return [self.items objectsAtIndexes:indexes];
}
- (void)enumerateObjectsUsingBlock:(void (^)(id, NSUInteger, BOOL *))block {
    [self.items enumerateObjectsUsingBlock:block];
}
@end

void GSKeepAwakeHold(BOOL hold) {
    assert(NSThread.isMainThread);
    Holds += hold ? 1 : -1;
    assert(Holds >= 0);
}
NSDictionary *GSRequest(NSDictionary *request, NSError **error) {
    @synchronized(Queued) {
        NSString *op = request[@"op"];
        if ([op isEqual:@"copy_list"]) {
            NSMutableArray *accounts = [NSMutableArray array];
            for (NSDictionary *account in Accounts)
                [accounts addObject:@{
                    @"name" : account[@"name"],
                    @"failed" : Failed[account[@"name"]] ?: @0
                }];
            return @{@"accounts" : accounts, @"auto" : @(Automatic), @"since" : @(Since)};
        }
        if ([op isEqual:@"copy_states"]) {
            NSArray *items = request[@"copyItems"];
            StateRequests++;
            MaxChunk = MAX(MaxChunk, items.count);
            NSMutableArray *states = [NSMutableArray array];
            for (NSDictionary *item in items) {
                assert([item[@"a"] length] && [item[@"m"] longLongValue] > 0);
                [states addObject:States[item[@"a"]]
                                      ?: [@"" stringByPaddingToLength:Accounts.count
                                                           withString:@"."
                                                      startingAtIndex:0]];
            }
            return @{@"states" : states};
        }
        if ([op isEqual:@"upload_summary"])
            return @{@"conditions" : @{@"online" : @YES, @"wifi" : @YES, @"charging" : @NO}};
        if ([op isEqual:@"options"])
            return @{@"paused" : @(Paused), @"wifiOnly" : @YES, @"chargingOnly" : @NO};
        if ([op isEqual:@"backlog"])
            return @{@"items" : BacklogFull ? @40 : @0, @"bytes" : @0};
        assert(!"unexpected request");
        return nil;
    }
}
NSArray<NSURL *> *GSExportAsset(PHAsset *asset, NSURL *directory, NSError **error) {
    @synchronized(Queued) {
        Exports++;
        [Directories addObject:directory.path];
        if ([Unreadable containsObject:asset.localIdentifier])
            return nil;
        NSURL *file = [directory URLByAppendingPathComponent:@"IMG.JPG"];
        assert([@"x" writeToURL:file atomically:YES encoding:NSUTF8StringEncoding error:nil]);
        return @[ file ];
    }
}
NSString *GSImportFilesWithOptions(NSArray<NSURL *> *files, NSString *account, NSString *quality,
                                   NSDate *date, NSString *identifier, NSDictionary *options,
                                   NSError **error) {
    @synchronized(Queued) {
        NSString *asset = options[@"copy"][@"a"];
        assert([account hasPrefix:@"copy:"] && [quality isEqual:@"original"] && !identifier);
        assert(date && [options[@"copy"][@"m"] longLongValue] > 0);
        assert([NSFileManager.defaultManager fileExistsAtPath:files.firstObject.path]);
        if (NoSpace) {
            *error = [NSError errorWithDomain:@"Gunshot"
                                         code:1
                                     userInfo:@{@"GSCoreError" : @"no_space"}];
            return nil;
        }
        [Queued
            addObject:[NSString stringWithFormat:@"%@>%@", asset, [account substringFromIndex:5]]];
        if (FailAsTheyQueue && [account isEqual:@"copy:b"])
            Failed[account] = @(Failed[account].integerValue + 1);
        return @"job";
    }
}

static PHAsset *Asset(NSString *identifier, NSTimeInterval created, PHAssetMediaType type) {
    PHAsset *asset = [PHAsset new];
    asset.localIdentifier = identifier;
    asset.creationDate = [NSDate dateWithTimeIntervalSince1970:created];
    asset.mediaType = type;
    return asset;
}
static void Spin(NSTimeInterval seconds) {
    [NSRunLoop.mainRunLoop runUntilDate:[NSDate dateWithTimeIntervalSinceNow:seconds]];
}
// Until nothing has run for a while (GSCopyCheck starts on its own queue).
static void Settle(void) {
    for (int quiet = 0, i = 0; quiet < 15; i++) {
        assert(i < 2000);
        Spin(0.01);
        quiet = [GSCopySnapshot()[@"running"] boolValue] ? 0 : quiet + 1;
    }
    assert(Holds == 0);
}
static void Reset(void) {
    Automatic = Paused = NoSpace = BacklogFull = FailAsTheyQueue = NO;
    States = @{};
    Failed = [NSMutableDictionary dictionary];
    Unreadable = [NSMutableSet set];
    [Queued removeAllObjects];
    Exports = StateRequests = MaxChunk = 0;
}
static NSString *Joined(void) {
    return [Queued componentsJoinedByString:@" "];
}

int main(void) {
    @autoreleasepool {
        Queued = [NSMutableArray array];
        Directories = [NSMutableSet set];
        GSCopyPoll = 0.01;
        Accounts = @[ @{@"name" : @"copy:b"}, @{@"name" : @"copy:c"} ];

        // Copy all: only what an account lacks or failed, newest first, one export each.
        Reset();
        Library = @[
            Asset(@"old", 100, PHAssetMediaTypeImage), Asset(@"new", 300, PHAssetMediaTypeVideo),
            Asset(@"mid", 200, PHAssetMediaTypeImage), Asset(@"done", 150, PHAssetMediaTypeImage),
            Asset(@"audio", 400, PHAssetMediaTypeUnknown)
        ];
        States = @{@"old" : @"cf", @"mid" : @"q.", @"done" : @"cc"};
        assert(GSCopyStart(nil));
        assert(!GSCopyStart(nil) && [GSCopySnapshot()[@"running"] boolValue]);
        Settle();
        assert([Joined() isEqual:@"new>b new>c mid>c old>c"]);
        assert(Exports == 3);
        NSDictionary *s = GSCopySnapshot();
        assert([s[@"checked"] isEqual:@4] && [s[@"total"] isEqual:@4] && [s[@"queued"] isEqual:@4]);
        assert([s[@"failed"] isEqual:@0] && !s[@"lastError"] && ![s[@"automatic"] boolValue]);
        for (NSString *directory in Directories)
            assert(![NSFileManager.defaultManager fileExistsAtPath:directory]);

        // Counts per account, asked in chunks the core accepts.
        Reset();
        NSMutableArray *many = [NSMutableArray array];
        NSMutableDictionary *states = [NSMutableDictionary dictionary];
        for (int i = 0; i < 250; i++) {
            NSString *identifier = [NSString stringWithFormat:@"%d", i];
            [many addObject:Asset(identifier, 1000 + i, PHAssetMediaTypeImage)];
            states[identifier] = i % 5 == 0 ? @"cq" : i % 5 == 1 ? @"f." : @"cc";
        }
        Library = many;
        States = states;
        NSDictionary *counts = GSCopyCounts(Accounts);
        NSDictionary *expected = @{
            @"total" : @250,
            @"copied" : @[ @200, @150 ],
            @"waiting" : @[ @0, @50 ],
            @"failed" : @[ @50, @0 ]
        };
        assert([counts isEqual:expected] && MaxChunk == 100 && StateRequests == 3);
        assert(!GSCopyCounts(@[ @{} ])); // The accounts changed meanwhile.

        // Automatic: only items since it was turned on, and failed or removed ones stay.
        Reset();
        Library = @[
            Asset(@"before", 100, PHAssetMediaTypeImage),
            Asset(@"after", 300, PHAssetMediaTypeImage),
            Asset(@"removed", 400, PHAssetMediaTypeImage)
        ];
        States = @{@"removed" : @"ff"};
        Since = 200;
        GSCopyCheck(); // Off.
        Settle();
        assert(!Queued.count && !StateRequests);
        Automatic = YES;
        Paused = YES;
        GSCopyCheck(); // Nothing may upload: no pass.
        Settle();
        assert(!StateRequests);
        Paused = NO;
        GSCopyCheck();
        Settle();
        assert([Joined() isEqual:@"after>b after>c"]);
        assert([GSCopySnapshot()[@"automatic"] boolValue]);

        // An item that cannot be read waits before an automatic retry; Copy all tries it.
        Reset();
        Automatic = YES;
        Library = @[ Asset(@"cloud", 300, PHAssetMediaTypeImage) ];
        [Unreadable addObject:@"cloud"];
        GSCopyCheck();
        Settle();
        GSCopyCheck();
        Settle();
        assert(Exports == 1 && [GSCopySnapshot()[@"failed"] isEqual:@1]);
        [Unreadable removeAllObjects];
        assert(GSCopyStart(nil));
        Settle();
        assert(Exports == 2 && Queued.count == 2);

        // An account that keeps failing gets nothing more; the others go on.
        Reset();
        Automatic = YES;
        Library = @[ Asset(@"one", 300, PHAssetMediaTypeImage) ];
        Failed[@"copy:b"] = @10;
        GSCopyCheck();
        Settle();
        assert([Joined() isEqual:@"one>c"]);
        assert([GSCopySnapshot()[@"lastError"] isEqual:@"copy_failing"]);

        // Copy all retries earlier failures, and stops after ten new ones.
        Reset();
        NSMutableArray *thirty = [NSMutableArray array];
        for (int i = 0; i < 30; i++)
            [thirty addObject:Asset([NSString stringWithFormat:@"%d", i], 1000 + i,
                                    PHAssetMediaTypeImage)];
        Library = thirty;
        Failed[@"copy:b"] = @12;
        FailAsTheyQueue = YES;
        assert(GSCopyStart(nil));
        Settle();
        NSArray *toB = [Queued
            filteredArrayUsingPredicate:[NSPredicate predicateWithFormat:@"SELF ENDSWITH '>b'"]];
        assert(toB.count == 10 && Queued.count == 40);

        // No room: the pass stops, and automatic copying does not export it again at once.
        Reset();
        Automatic = YES;
        NoSpace = YES;
        Library = @[
            Asset(@"big", 300, PHAssetMediaTypeVideo), Asset(@"next", 250, PHAssetMediaTypeImage)
        ];
        GSCopyCheck();
        Settle();
        assert(Exports == 1 && [GSCopySnapshot()[@"lastError"] isEqual:@"no_space"]);
        NoSpace = NO;
        GSCopyCheck();
        Settle();
        assert([Joined() isEqual:@"next>b next>c"] && Exports == 2);

        // Waiting for the upload conditions, stopped by the user.
        Reset();
        Library = @[ Asset(@"w", 300, PHAssetMediaTypeImage) ];
        Paused = YES;
        assert(GSCopyStart(nil));
        Spin(0.1);
        assert([GSCopySnapshot()[@"waiting"] boolValue] && Holds == 1);
        GSCopyStop();
        Settle();
        assert(!Queued.count);

        // Copy all takes over from an automatic pass that is running.
        Reset();
        Automatic = YES;
        Since = 200;
        Library =
            @[ Asset(@"a", 300, PHAssetMediaTypeImage), Asset(@"b", 100, PHAssetMediaTypeImage) ];
        BacklogFull = YES; // The automatic pass waits for room.
        GSCopyCheck();
        for (int i = 0; ![GSCopySnapshot()[@"waiting"] boolValue]; i++) {
            assert(i < 500);
            Spin(0.01);
        }
        assert([GSCopySnapshot()[@"automatic"] boolValue]);
        assert(GSCopyStart(nil));
        assert(![GSCopySnapshot()[@"automatic"] boolValue] && !GSCopyStart(nil));
        Spin(0.1);
        BacklogFull = NO;
        Settle();
        NSSet *all = [NSSet setWithObjects:@"a>b", @"a>c", @"b>b", @"b>c", nil];
        assert(Queued.count == 4 && [[NSSet setWithArray:Queued] isEqual:all]);
        assert(![GSCopySnapshot()[@"automatic"] boolValue]);
        puts("PASS copy sync to other accounts");
    }
    return 0;
}
