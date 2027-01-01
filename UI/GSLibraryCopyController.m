#import "GSLibraryCopyController.h"
#import "../Native/GSKeepAwake.h"
#import "../Shared/GSLocalization.h"
#import "../Shared/IPCProtocol.h"
#import "GSCopyController.h"

// Accounts the user unchecked; a new account is chosen until then.
static NSString *const GSLibrarySkipped = @"GSLibraryCopySkippedAccounts";

static NSString *GSLibraryBytes(id value) {
    return [NSByteCountFormatter stringFromByteCount:[value longLongValue]
                                          countStyle:NSByteCountFormatterCountStyleFile];
}

// Keeps the screen on while a scan or copy runs, also after this screen is left: copying
// stops when the app is suspended. Main thread.
static void GSLibraryWatch(void) {
    static NSTimer *timer;
    if (timer)
        return;
    GSKeepAwakeHold(YES);
    timer = [NSTimer
        scheduledTimerWithTimeInterval:5
                               repeats:YES
                                 block:^(NSTimer *unused) {
                                     dispatch_async(
                                         dispatch_get_global_queue(QOS_CLASS_UTILITY, 0), ^{
                                             NSDictionary *status =
                                                 GSRequest(@{@"op" : @"library_status"}, nil);
                                             dispatch_async(dispatch_get_main_queue(), ^{
                                                 if (!timer || !status || [status[@"mode"] length])
                                                     return;
                                                 [timer invalidate];
                                                 timer = nil;
                                                 GSKeepAwakeHold(NO);
                                             });
                                         });
                                 }];
}

@interface GSLibraryCopyController ()
@property (nonatomic, strong) NSDictionary *status;
@property (nonatomic, strong) NSTimer *timer;
@property (nonatomic) BOOL loading, signingIn;
@end

static const NSInteger GSFromSection = 0, GSToSection = 1, GSRunSection = 2;

@implementation GSLibraryCopyController
- (void)viewDidLoad {
    [super viewDidLoad];
    self.title = GSL(@"Copy a Google Photos library");
    self.tableView.rowHeight = UITableViewAutomaticDimension;
    self.tableView.estimatedRowHeight = 56;
}
- (void)viewWillAppear:(BOOL)animated {
    [super viewWillAppear:animated];
    [self refresh];
    __weak GSLibraryCopyController *weak = self;
    self.timer = [NSTimer scheduledTimerWithTimeInterval:2
                                                 repeats:YES
                                                   block:^(NSTimer *timer) {
                                                       [weak refresh];
                                                   }];
}
- (void)viewWillDisappear:(BOOL)animated {
    [super viewWillDisappear:animated];
    [self.timer invalidate];
    self.timer = nil;
}
- (void)refresh {
    if (self.loading)
        return;
    self.loading = YES;
    __weak GSLibraryCopyController *weak = self;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_UTILITY, 0), ^{
        NSDictionary *status = GSRequest(@{@"op" : @"library_status"}, nil);
        dispatch_async(dispatch_get_main_queue(), ^{
            GSLibraryCopyController *view = weak;
            if (!view)
                return;
            view.loading = NO;
            if (!status)
                return;
            view.status = status;
            if ([status[@"mode"] length])
                GSLibraryWatch();
            [view reload];
        });
    });
}
- (void)reload {
    if (!self.tableView.tracking && !self.tableView.dragging && !self.tableView.decelerating &&
        !self.presentedViewController)
        [self.tableView reloadData];
}

- (NSString *)source {
    NSString *source = self.status[@"source"];
    return [source isKindOfClass:NSString.class] && source.length ? source : nil;
}
- (NSArray<NSDictionary *> *)accounts {
    NSArray *accounts = self.status[@"accounts"];
    return [accounts isKindOfClass:NSArray.class] ? accounts : @[];
}
- (NSDictionary *)list {
    NSDictionary *list = self.status[@"list"];
    return [list isKindOfClass:NSDictionary.class] ? list : nil;
}
- (NSString *)mode {
    NSString *mode = self.status[@"mode"];
    return [mode isKindOfClass:NSString.class] ? mode : @"";
}
- (NSSet *)skipped {
    return
        [NSSet setWithArray:[NSUserDefaults.standardUserDefaults stringArrayForKey:GSLibrarySkipped]
                                ?: @[]];
}
- (NSArray<NSString *> *)chosen {
    NSMutableArray *chosen = [NSMutableArray array];
    for (NSDictionary *account in self.accounts)
        if (![self.skipped containsObject:account[@"email"]])
            [chosen addObject:account[@"email"]];
    return chosen;
}

- (NSInteger)numberOfSectionsInTableView:(UITableView *)tableView {
    return 3;
}
- (NSInteger)tableView:(UITableView *)tableView numberOfRowsInSection:(NSInteger)section {
    if (section == GSFromSection)
        return self.source ? 2 : 1; // The account, and its photo list.
    if (section == GSToSection)
        return MAX(self.accounts.count, 1);
    return 1;
}
- (NSString *)tableView:(UITableView *)tableView titleForHeaderInSection:(NSInteger)section {
    return section == GSFromSection ? GSL(@"Copy from")
           : section == GSToSection ? GSL(@"Copy to")
                                    : nil;
}
- (NSString *)tableView:(UITableView *)tableView titleForFooterInSection:(NSInteger)section {
    if (section == GSFromSection)
        return GSL(@"The account that has the photos. It is only read: nothing in it is changed "
                   @"or deleted. The sign-in stays on this iPhone until you remove it.");
    if (section == GSToSection)
        return GSL(@"Checked accounts receive the photos. Add accounts on the previous screen.");
    return GSL(@"Each file is downloaded once, uploaded to the checked accounts that do not have "
               @"it, then deleted from this iPhone. Copying follows Upload settings (Wi-Fi only, "
               @"charging only, pause) and runs while Google Photos is open; start again to "
               @"continue. A video without a location gets the one Google Photos lists. The "
               @"trash, albums, favourites and descriptions are not copied.");
}

// What the running copy is doing, or how the last one ended.
- (NSString *)runStatus {
    NSDictionary *s = self.status;
    NSMutableArray *lines = [NSMutableArray array];
    unsigned long total = [s[@"total"] unsignedLongValue],
                  finished = [s[@"finished"] unsignedLongValue],
                  copied = [s[@"copied"] unsignedLongValue], had = [s[@"had"] unsignedLongValue],
                  failed = [s[@"failed"] unsignedLongValue];
    if ([self.mode isEqual:@"copy"]) {
        [lines addObject:[NSString stringWithFormat:GSL(@"%lu of %lu done · %@ downloaded"),
                                                    finished, total, GSLibraryBytes(s[@"bytes"])]];
        if ([s[@"waiting"] boolValue])
            [lines addObject:GSL(@"Waiting for the upload conditions.")];
        if ([s[@"limited"] boolValue])
            [lines addObject:GSL(@"Google is limiting some downloads. They wait and are tried "
                                 @"again; other files go on.")];
    } else if (!self.mode.length && finished) {
        [lines addObject:[NSString stringWithFormat:GSL(@"Last run: %lu copied, %lu already "
                                                        @"there, %lu failed of %lu."),
                                                    copied, had, failed, total]];
    }
    if ([s[@"postponed"] unsignedLongValue])
        [lines addObject:[NSString stringWithFormat:GSL(@"Google is still limiting downloads: %lu "
                                                        @"files are left. Copy again in some "
                                                        @"hours."),
                                                    [s[@"postponed"] unsignedLongValue]]];
    NSArray *unconfirmed = s[@"unconfirmed"];
    if ([unconfirmed isKindOfClass:NSArray.class] && unconfirmed.count)
        [lines addObject:[NSString stringWithFormat:GSL(@"Copied, but only the size could be "
                                                        @"checked: %@"),
                                                    [unconfirmed componentsJoinedByString:@", "]]];
    if (failed && [s[@"lastFailure"] length])
        [lines addObject:s[@"lastFailure"]];
    if ([s[@"problem"] length])
        [lines addObject:s[@"problem"]];
    return lines.count ? [lines componentsJoinedByString:@"\n"] : nil;
}

- (UITableViewCell *)tableView:(UITableView *)tableView cellForRowAtIndexPath:(NSIndexPath *)path {
    UITableViewCell *cell = [[UITableViewCell alloc] initWithStyle:UITableViewCellStyleSubtitle
                                                   reuseIdentifier:nil];
    cell.textLabel.numberOfLines = 0;
    cell.detailTextLabel.numberOfLines = 0;
    cell.detailTextLabel.textColor = UIColor.secondaryLabelColor;
    NSDictionary *list = self.list;
    if (path.section == GSFromSection && path.row == 0) {
        cell.textLabel.text = self.source
                                  ?: self.signingIn ? GSL(@"Signing in…")
                                                    : GSL(@"Choose the account to copy from…");
        if (!self.source)
            cell.textLabel.textColor = tableView.tintColor;
        cell.imageView.image = [UIImage systemImageNamed:@"person.crop.circle"];
    } else if (path.section == GSFromSection) {
        cell.imageView.image = [UIImage systemImageNamed:@"list.bullet.rectangle"];
        if ([self.mode isEqual:@"scan"]) {
            cell.textLabel.text = GSL(@"Stop reading");
            cell.textLabel.textColor = UIColor.systemRedColor;
            cell.detailTextLabel.text =
                [self.status[@"waiting"] boolValue]
                    ? GSL(@"Waiting for the upload conditions.")
                    : [NSString stringWithFormat:GSL(@"Listing the library: %lu items so far"),
                                                 [self.status[@"listed"] unsignedLongValue]];
        } else if (list) {
            cell.textLabel.text = [NSString stringWithFormat:GSL(@"%lu files, %@"),
                                                             [list[@"files"] unsignedLongValue],
                                                             GSLibraryBytes(list[@"size"])];
            NSString *date = [NSDateFormatter
                localizedStringFromDate:[NSDate dateWithTimeIntervalSince1970:[list[@"scanned"]
                                                                                  doubleValue]]
                              dateStyle:NSDateFormatterMediumStyle
                              timeStyle:NSDateFormatterShortStyle];
            cell.detailTextLabel.text = [NSString
                stringWithFormat:GSL(@"Photos %lu · Live Photos %lu · Videos %lu\nRead %@ · tap "
                                     @"to read again"),
                                 [list[@"photos"] unsignedLongValue],
                                 [list[@"live"] unsignedLongValue],
                                 [list[@"videos"] unsignedLongValue], date];
        } else {
            cell.textLabel.text = GSL(@"Read the photo list");
            cell.textLabel.textColor = tableView.tintColor;
        }
    } else if (path.section == GSToSection) {
        if (!self.accounts.count) {
            cell.textLabel.text = GSL(@"No accounts yet");
            cell.textLabel.textColor = UIColor.secondaryLabelColor;
            cell.selectionStyle = UITableViewCellSelectionStyleNone;
            return cell;
        }
        NSDictionary *account = self.accounts[path.row];
        cell.textLabel.text = account[@"email"];
        if (list)
            cell.detailTextLabel.text = [NSString
                stringWithFormat:GSL(@"%lu of %lu copied"), [account[@"copied"] unsignedLongValue],
                                 [list[@"files"] unsignedLongValue]];
        cell.accessoryType = [self.skipped containsObject:account[@"email"]]
                                 ? UITableViewCellAccessoryNone
                                 : UITableViewCellAccessoryCheckmark;
    } else {
        BOOL copying = [self.mode isEqual:@"copy"];
        cell.textLabel.text = copying ? GSL(@"Stop copying") : GSL(@"Copy photos…");
        cell.textLabel.textColor = copying                     ? UIColor.systemRedColor
                                   : list && self.chosen.count ? tableView.tintColor
                                                               : UIColor.secondaryLabelColor;
        cell.detailTextLabel.text = [self runStatus];
        cell.imageView.image =
            [UIImage systemImageNamed:copying ? @"stop.circle" : @"icloud.and.arrow.down"];
    }
    return cell;
}

- (void)tableView:(UITableView *)tableView didSelectRowAtIndexPath:(NSIndexPath *)path {
    [tableView deselectRowAtIndexPath:path animated:YES];
    if (!self.status)
        return;
    if (path.section == GSFromSection && path.row == 0) {
        if (self.source)
            [self changeSource:path];
        else if (!self.signingIn)
            [self signIn];
    } else if (path.section == GSFromSection) {
        [self send:@{@"op" : [self.mode isEqual:@"scan"] ? @"library_stop" : @"library_scan"}];
    } else if (path.section == GSToSection && self.accounts.count) {
        NSMutableSet *skipped = [self.skipped mutableCopy];
        NSString *email = self.accounts[path.row][@"email"];
        if ([skipped containsObject:email])
            [skipped removeObject:email];
        else
            [skipped addObject:email];
        [NSUserDefaults.standardUserDefaults setObject:skipped.allObjects forKey:GSLibrarySkipped];
        [tableView reloadData];
    } else if (path.section == GSRunSection) {
        if ([self.mode isEqual:@"copy"])
            [self send:@{@"op" : @"library_stop"}];
        else
            [self askHowMany];
    }
}

- (void)message:(NSString *)message {
    UIAlertController *alert =
        [UIAlertController alertControllerWithTitle:GSL(@"Copy a Google Photos library")
                                            message:message
                                     preferredStyle:UIAlertControllerStyleAlert];
    [alert addAction:[UIAlertAction actionWithTitle:GSL(@"OK")
                                              style:UIAlertActionStyleCancel
                                            handler:nil]];
    [self presentViewController:alert animated:YES completion:nil];
}
- (void)send:(NSDictionary *)request {
    __weak GSLibraryCopyController *weak = self;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        NSError *error = nil;
        NSDictionary *reply = GSRequest(request, &error);
        dispatch_async(dispatch_get_main_queue(), ^{
            GSLibraryCopyController *view = weak;
            if (!view)
                return;
            [view refresh];
            if (!reply)
                [view message:error.localizedDescription ?: GSL(@"Copy failed. Try again.")];
        });
    });
}

- (void)signIn {
    GSCopySignInController *web = [GSCopySignInController new];
    __weak GSLibraryCopyController *weak = self;
    web.token = ^(NSString *token) {
        [weak finishSignIn:token];
    };
    UINavigationController *navigation =
        [[UINavigationController alloc] initWithRootViewController:web];
    [self presentViewController:navigation animated:YES completion:nil];
}
- (void)finishSignIn:(NSString *)token {
    self.signingIn = YES;
    [self.tableView reloadData];
    __weak GSLibraryCopyController *weak = self;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        NSError *error = nil;
        NSDictionary *reply =
            GSRequest(@{@"op" : @"library_source_add", @"secret" : token}, &error);
        NSString *word = error.userInfo[@"GSCoreError"];
        dispatch_async(dispatch_get_main_queue(), ^{
            GSLibraryCopyController *view = weak;
            if (!view)
                return;
            view.signingIn = NO;
            [view.tableView reloadData];
            [view refresh];
            if (!reply)
                [view message:[word isEqual:@"copy_source"]
                                  ? GSL(@"This account receives copies. Remove it on the previous "
                                        @"screen to copy from it.")
                                  : GSL(@"Google did not accept the sign-in. Check the connection "
                                        @"and try again.")];
        });
    });
}
- (void)changeSource:(NSIndexPath *)path {
    UIAlertController *sheet =
        [UIAlertController alertControllerWithTitle:self.source
                                            message:nil
                                     preferredStyle:UIAlertControllerStyleActionSheet];
    __weak GSLibraryCopyController *weak = self;
    [sheet addAction:[UIAlertAction actionWithTitle:GSL(@"Sign in")
                                              style:UIAlertActionStyleDefault
                                            handler:^(UIAlertAction *action) {
                                                [weak signIn];
                                            }]];
    [sheet addAction:[UIAlertAction actionWithTitle:GSL(@"Remove account")
                                              style:UIAlertActionStyleDestructive
                                            handler:^(UIAlertAction *action) {
                                                [weak send:@{@"op" : @"library_source_remove"}];
                                            }]];
    [sheet addAction:[UIAlertAction actionWithTitle:GSL(@"Cancel")
                                              style:UIAlertActionStyleCancel
                                            handler:nil]];
    if (sheet.popoverPresentationController) {
        UITableViewCell *cell = [self.tableView cellForRowAtIndexPath:path];
        sheet.popoverPresentationController.sourceView = cell ?: self.view;
        sheet.popoverPresentationController.sourceRect = (cell ?: self.view).bounds;
    }
    [self presentViewController:sheet animated:YES completion:nil];
}

- (void)askHowMany {
    NSArray *chosen = self.chosen;
    if (!self.list) {
        [self message:GSL(@"Read the photo list first.")];
        return;
    }
    if (!chosen.count) {
        [self message:GSL(@"Check at least one account to copy to.")];
        return;
    }
    UIAlertController *ask = [UIAlertController
        alertControllerWithTitle:GSL(@"Copy photos…")
                         message:GSL(@"How many photos and videos to copy now? Leave empty for "
                                     @"all. Files already copied are skipped.")
                  preferredStyle:UIAlertControllerStyleAlert];
    [ask addTextFieldWithConfigurationHandler:^(UITextField *field) {
        field.keyboardType = UIKeyboardTypeNumberPad;
        field.placeholder = @"100";
    }];
    __weak GSLibraryCopyController *weak = self;
    __weak UIAlertController *weakAsk = ask;
    void (^start)(BOOL) = ^(BOOL newest) {
        NSString *text = [weakAsk.textFields.firstObject.text
            stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceCharacterSet];
        long long count = text.longLongValue;
        // Empty means all; anything that is not a positive number does not.
        if (text.length && count <= 0) {
            [weak message:GSL(@"Enter a number, or leave it empty for all.")];
            return;
        }
        [weak send:@{
            @"op" : @"library_copy",
            @"targets" : chosen,
            @"max" : @(count),
            @"newest" : newest ? @YES : @NO
        }];
        GSLibraryWatch();
    };
    [ask addAction:[UIAlertAction actionWithTitle:GSL(@"Oldest first")
                                            style:UIAlertActionStyleDefault
                                          handler:^(UIAlertAction *action) {
                                              start(NO);
                                          }]];
    [ask addAction:[UIAlertAction actionWithTitle:GSL(@"Newest first")
                                            style:UIAlertActionStyleDefault
                                          handler:^(UIAlertAction *action) {
                                              start(YES);
                                          }]];
    [ask addAction:[UIAlertAction actionWithTitle:GSL(@"Cancel")
                                            style:UIAlertActionStyleCancel
                                          handler:nil]];
    [self presentViewController:ask animated:YES completion:nil];
}
@end
