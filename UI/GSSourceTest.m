#import "GSSourceTest.h"
#import "../Media/GSExporter.h"
#import "../Native/GSKeepAwake.h"
#import "../Shared/GSLocalization.h"
#import "../Shared/IPCProtocol.h"
#import <AVFoundation/AVFoundation.h>
#import <ImageIO/ImageIO.h>

static NSString *GSSourceID; // Set while a test runs; main thread.
static NSString *GSSourceText;

static NSString *GSSourceBytes(id value) {
    return [NSByteCountFormatter stringFromByteCount:[value longLongValue]
                                          countStyle:NSByteCountFormatterCountStyleFile];
}

static NSString *GSSourceDay(id milliseconds) {
    if (![milliseconds longLongValue])
        return @"unknown";
    NSDateFormatter *format = [NSDateFormatter new];
    format.locale = [NSLocale localeWithLocaleIdentifier:@"en_US_POSIX"];
    format.dateFormat = @"yyyy-MM-dd";
    return
        [format stringFromDate:[NSDate dateWithTimeIntervalSince1970:[milliseconds longLongValue] /
                                                                     1000.0]];
}

static NSString *GSYes(BOOL value) {
    return value ? @"yes" : @"no";
}

// Whether a downloaded file still says where and when it was taken.
static NSString *GSSourceInside(NSURL *file) {
    NSString *type = file.pathExtension.lowercaseString;
    if ([@[ @"mov", @"mp4" ] containsObject:type]) {
        AVURLAsset *video = [AVURLAsset URLAssetWithURL:file options:nil];
        BOOL location = NO;
        for (AVMetadataItem *item in video.metadata)
            if ([item.commonKey isEqual:AVMetadataCommonKeyLocation])
                location = YES;
        return
            [NSString stringWithFormat:@"Location inside file: %@ · Capture date inside file: %@",
                                       GSYes(location), GSYes(video.creationDate != nil)];
    }
    CGImageSourceRef source = CGImageSourceCreateWithURL((__bridge CFURLRef)file, NULL);
    if (!source)
        return nil;
    NSDictionary *properties =
        CFBridgingRelease(CGImageSourceCopyPropertiesAtIndex(source, 0, NULL));
    CFRelease(source);
    if (!properties)
        return nil;
    NSDictionary *gps = properties[(__bridge NSString *)kCGImagePropertyGPSDictionary];
    NSDictionary *exif = properties[(__bridge NSString *)kCGImagePropertyExifDictionary];
    return [NSString
        stringWithFormat:@"Location inside file: %@ · Capture date inside file: %@",
                         GSYes(gps[(__bridge NSString *)kCGImagePropertyGPSLatitude] != nil),
                         GSYes(exif[(__bridge NSString *)kCGImagePropertyExifDateTimeOriginal] !=
                               nil)];
}

// Exact byte counts: a file a few bytes off was rewritten, not merely rounded.
static NSString *GSSourceExact(id value) {
    return [NSString stringWithFormat:@"%lld bytes", [value longLongValue]];
}

static NSString *GSSourceCheck(NSDictionary *check) {
    NSArray *hashes = [check[@"hashes"] isKindOfClass:NSArray.class] ? check[@"hashes"] : nil;
    return
        [NSString stringWithFormat:@"matches: %@ · Google: %@",
                                   hashes.count ? [hashes componentsJoinedByString:@"+"] : @"none",
                                   check[@"google"] ?: @"-"];
}

static NSString *GSSourceSample(NSDictionary *sample, NSURL *directory) {
    NSMutableString *text = [NSMutableString
        stringWithFormat:@"\n%@ .%@ %@ (%@), taken %@, origin %@\n",
                         [sample[@"kind"] uppercaseString],
                         [sample[@"ext"] stringByReplacingOccurrencesOfString:@"." withString:@""],
                         GSSourceBytes(sample[@"size"]), GSSourceExact(sample[@"size"]),
                         GSSourceDay(sample[@"taken"]), sample[@"origin"]];
    [text appendFormat:@"  Google lists a location: %@ %@\n",
                       GSYes([sample[@"location"] boolValue]), sample[@"place"] ?: @""];
    [text appendFormat:@"  Listed fingerprints: %@\n", sample[@"agree"]];
    [text appendFormat:@"  Downloaded the original (byte-exact): %@\n",
                       [sample[@"matched"] boolValue] ? @"YES" : @"NO"];
    NSString *file = [sample[@"file"] isKindOfClass:NSString.class] ? sample[@"file"] : nil;
    if (file.length) {
        NSString *inside =
            GSSourceInside([directory URLByAppendingPathComponent:file.lastPathComponent]);
        if (inside)
            [text appendFormat:@"  %@\n", inside];
    }
    for (NSDictionary *attempt in sample[@"attempts"]) {
        [text appendFormat:@"  Try %@: %@ %@ %@\n", attempt[@"field"], attempt[@"type"] ?: @"-",
                           attempt[@"brand"] ?: @"", GSSourceExact(attempt[@"bytes"])];
        [text appendFormat:@"    %@\n", attempt[@"error"] ?: GSSourceCheck(attempt)];
    }
    NSArray *entries = [sample[@"entries"] isKindOfClass:NSArray.class] ? sample[@"entries"] : nil;
    for (NSDictionary *entry in entries)
        [text appendFormat:@"  In the zip: %@ %@ · %@\n", entry[@"ext"],
                           GSSourceExact(entry[@"bytes"]), GSSourceCheck(entry)];
    if (sample[@"error"])
        [text appendFormat:@"  Error: %@\n", sample[@"error"]];
    return text;
}

static NSString *GSSourceReportFrom(NSDictionary *r, NSURL *directory) {
    NSArray *samples = [r[@"samples"] isKindOfClass:NSArray.class] ? r[@"samples"] : @[];
    NSUInteger matched = 0;
    for (NSDictionary *sample in samples)
        matched += [sample[@"matched"] boolValue];
    NSMutableString *text = [NSMutableString stringWithString:@"Pixel source test\n"];
    [text appendFormat:@"Originals downloaded byte-exact: %lu of %lu\n", (unsigned long)matched,
                       (unsigned long)samples.count];
    [text appendFormat:@"Account: %@\n", r[@"email"]];
    [text appendFormat:@"Items listed: %@ (photos %@, Live Photos %@, videos %@, in trash %@)\n",
                       r[@"listed"], r[@"photos"], r[@"live"], r[@"videos"], r[@"trashed"]];
    [text appendFormat:@"Total size without trash: %@\n", GSSourceBytes(r[@"bytes"])];
    [text appendFormat:@"Taken: %@ to %@\n", GSSourceDay(r[@"oldest"]), GSSourceDay(r[@"newest"])];
    [text appendFormat:@"With location %@ · Original quality %@ · Using storage %@\n",
                       r[@"location"], r[@"original"], r[@"charged"]];
    [text appendFormat:@"From partner %@ · From shared %@ · No fingerprint %@ · Secondary %@\n",
                       r[@"partner"], r[@"shared"], r[@"noHash"], r[@"nonCanonical"]];
    if (r[@"error"])
        [text appendFormat:@"Listing stopped early: %@\n", r[@"error"]];
    for (NSDictionary *sample in samples)
        [text appendString:GSSourceSample(sample, directory)];
    [text appendString:@"\nDetails for support (field numbers and lengths only)\n"];
    for (NSDictionary *sample in samples)
        [text appendFormat:@"%@ item: %@\n%@ reply: %@\n", sample[@"kind"], sample[@"shape"],
                           sample[@"kind"], sample[@"reply"] ?: @"-"];
    return text;
}

BOOL GSSourceTestRunning(void) {
    return GSSourceID != nil;
}
NSString *GSSourceTestReport(void) {
    return GSSourceText;
}

BOOL GSSourceTestStart(NSString *token) {
    long long room = GSRemoteDownloadLimit(); // -1: unknown.
    if (GSSourceID || room == 0)
        return NO;
    NSString *identifier = NSUUID.UUID.UUIDString;
    NSURL *directory =
        [NSURL fileURLWithPath:[NSTemporaryDirectory() stringByAppendingPathComponent:identifier]
                   isDirectory:YES];
    if (![NSFileManager.defaultManager createDirectoryAtURL:directory
                                withIntermediateDirectories:YES
                                                 attributes:@{
                                                     NSFilePosixPermissions : @0700
                                                 }
                                                      error:nil])
        return NO;
    GSSourceID = identifier;
    GSSourceText = nil;
    GSKeepAwakeHold(YES);
    NSDictionary *request = @{
        @"op" : @"remote_source_test",
        @"secret" : token ?: @"",
        @"id" : identifier,
        @"dest" : directory.path,
        @"max" : @(MAX(room, 0))
    };
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        @autoreleasepool {
            NSError *error = nil;
            NSDictionary *reply = GSRequest(request, &error);
            NSString *word = error.userInfo[@"GSCoreError"];
            NSString *text =
                [reply[@"email"] isKindOfClass:NSString.class]
                    ? GSSourceReportFrom(reply, directory)
                : [word isEqual:@"cancelled"]
                    ? nil
                    : [NSString stringWithFormat:@"Pixel source test\nThe test did not run (%@). "
                                                 @"Sign in again and retry.",
                                                 word ?: @"no reply"];
            [NSFileManager.defaultManager removeItemAtURL:directory error:nil];
            dispatch_async(dispatch_get_main_queue(), ^{
                GSSourceText = text;
                GSSourceID = nil;
                GSKeepAwakeHold(NO);
            });
        }
    });
    return YES;
}

void GSSourceTestStop(void) {
    NSString *identifier = GSSourceID;
    if (!identifier)
        return;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        GSRequest(@{@"op" : @"remote_cancel", @"id" : identifier}, nil);
    });
}

NSString *GSSourceTestProgress(void) {
    __block NSString *identifier = nil;
    dispatch_sync(dispatch_get_main_queue(), ^{
        identifier = GSSourceID;
    });
    NSDictionary *p =
        identifier ? GSRequest(@{@"op" : @"remote_progress", @"id" : identifier}, nil) : nil;
    if (![p[@"active"] boolValue])
        return nil;
    long long done = [p[@"done"] longLongValue], total = [p[@"total"] longLongValue];
    if (total < 0)
        return [NSString
            stringWithFormat:GSL(@"Listing the library: %lu items so far"), (unsigned long)done];
    return [NSString stringWithFormat:GSL(@"Downloading a test file: %@ of %@"),
                                      GSSourceBytes(@(done)), GSSourceBytes(@(total))];
}

@implementation GSSourceReportController
- (void)viewDidLoad {
    [super viewDidLoad];
    self.title = GSL(@"Test result");
    UITextView *view = [[UITextView alloc] initWithFrame:self.view.bounds];
    view.autoresizingMask = UIViewAutoresizingFlexibleWidth | UIViewAutoresizingFlexibleHeight;
    view.editable = NO;
    view.alwaysBounceVertical = YES;
    view.font = [UIFont monospacedSystemFontOfSize:12 weight:UIFontWeightRegular];
    view.textContainerInset = UIEdgeInsetsMake(12, 12, 12, 12);
    view.text = GSSourceText;
    self.view.backgroundColor = UIColor.systemBackgroundColor;
    [self.view addSubview:view];
    self.navigationItem.rightBarButtonItem =
        [[UIBarButtonItem alloc] initWithBarButtonSystemItem:UIBarButtonSystemItemAction
                                                      target:self
                                                      action:@selector(share:)];
}
- (void)share:(UIBarButtonItem *)button {
    if (!GSSourceText)
        return;
    UIActivityViewController *share =
        [[UIActivityViewController alloc] initWithActivityItems:@[ GSSourceText ]
                                          applicationActivities:nil];
    share.popoverPresentationController.barButtonItem = button;
    [self presentViewController:share animated:YES completion:nil];
}
@end
