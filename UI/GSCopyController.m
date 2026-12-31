#import "GSCopyController.h"
#import "GSSourceTest.h"
#import "../Media/GSCopySync.h"
#import "../Shared/GSLocalization.h"
#import "../Shared/IPCProtocol.h"
#import <Photos/Photos.h>
#import <WebKit/WebKit.h>

#pragma mark - Google sign-in
// Google's Embedded Setup page in a private web view. Once the sign-in is accepted it
// sets an "oauth_token" cookie, which the core exchanges for a Google Photos sign-in.
// Flow adapted from g8row/PhotosBackup (MIT).
@interface GSCopySignInController : UIViewController
@property (nonatomic, copy) void (^token)(NSString *token);
@property (nonatomic, strong) WKWebView *web;
@property (nonatomic, strong) NSTimer *poll;
@property (nonatomic) BOOL done;
@end
@implementation GSCopySignInController
- (void)viewDidLoad {
    [super viewDidLoad];
    self.title = GSL(@"Sign in");
    self.view.backgroundColor = UIColor.systemBackgroundColor;
    self.navigationItem.leftBarButtonItem =
        [[UIBarButtonItem alloc] initWithBarButtonSystemItem:UIBarButtonSystemItemCancel
                                                      target:self
                                                      action:@selector(cancel)];
    WKWebViewConfiguration *configuration = [WKWebViewConfiguration new];
    // Nothing of this sign-in is kept by the web view.
    configuration.websiteDataStore = WKWebsiteDataStore.nonPersistentDataStore;
    self.web = [[WKWebView alloc] initWithFrame:self.view.bounds configuration:configuration];
    self.web.autoresizingMask = UIViewAutoresizingFlexibleWidth | UIViewAutoresizingFlexibleHeight;
    NSString *version = UIDevice.currentDevice.systemVersion;
    self.web.customUserAgent = [NSString
        stringWithFormat:@"Mozilla/5.0 (iPhone; CPU iPhone OS %@ like Mac OS X) "
                         @"AppleWebKit/605.1.15 (KHTML, like Gecko) Version/%@ Mobile/15E148 "
                         @"Safari/604.1",
                         [version stringByReplacingOccurrencesOfString:@"." withString:@"_"],
                         version];
    [self.view addSubview:self.web];
    [self.web loadRequest:[NSURLRequest
                              requestWithURL:[NSURL URLWithString:@"https://accounts.google.com/"
                                                                  @"EmbeddedSetup"]]];
    __weak GSCopySignInController *weak = self;
    // After "I agree" the page keeps spinning; the cookie is the answer.
    self.poll = [NSTimer scheduledTimerWithTimeInterval:0.6
                                                repeats:YES
                                                  block:^(NSTimer *timer) {
                                                      [weak look];
                                                  }];
}
- (void)look {
    __weak GSCopySignInController *weak = self;
    [self.web.configuration.websiteDataStore.httpCookieStore
        getAllCookies:^(NSArray<NSHTTPCookie *> *cookies) {
            GSCopySignInController *view = weak;
            if (!view || view.done)
                return;
            for (NSHTTPCookie *cookie in cookies)
                if ([cookie.name isEqual:@"oauth_token"] &&
                    [cookie.domain containsString:@"accounts.google.com"] && cookie.value.length) {
                    view.done = YES;
                    [view.poll invalidate];
                    void (^token)(NSString *) = view.token;
                    NSString *value = cookie.value;
                    [view dismissViewControllerAnimated:YES
                                             completion:^{
                                                 if (token)
                                                     token(value);
                                             }];
                    return;
                }
        }];
}
- (void)cancel {
    self.done = YES;
    [self.poll invalidate];
    [self dismissViewControllerAnimated:YES completion:nil];
}
- (void)viewDidDisappear:(BOOL)animated {
    [super viewDidDisappear:animated];
    [self.poll invalidate];
}
@end

#pragma mark - Copy to other accounts
@interface GSCopyController ()
@property (nonatomic, strong) NSArray<NSDictionary *> *accounts;
@property (nonatomic, strong) NSDictionary *counts;
@property (nonatomic) BOOL automatic, signingIn, loading, counting;
@property (nonatomic) NSTimeInterval counted;
@property (nonatomic, strong) NSTimer *timer;
@property (nonatomic, copy) NSString *testing;
@end

static const NSInteger GSCopyAccountsSection = 0, GSCopyNewSection = 1, GSCopyAllSection = 2,
                       GSCopySourceSection = 3;

@implementation GSCopyController
- (void)viewDidLoad {
    [super viewDidLoad];
    self.title = GSL(@"Copy to other accounts");
    self.accounts = @[];
    self.tableView.rowHeight = UITableViewAutomaticDimension;
    self.tableView.estimatedRowHeight = 56;
}
- (void)viewWillAppear:(BOOL)animated {
    [super viewWillAppear:animated];
    [self refresh];
    __weak GSCopyController *weak = self;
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
    __weak GSCopyController *weak = self;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_UTILITY, 0), ^{
        NSDictionary *list = GSRequest(@{@"op" : @"copy_list"}, nil);
        NSString *testing = GSSourceTestProgress();
        dispatch_async(dispatch_get_main_queue(), ^{
            GSCopyController *view = weak;
            if (!view)
                return;
            view.loading = NO;
            view.testing = testing;
            NSArray *accounts = [list isKindOfClass:NSDictionary.class] ? list[@"accounts"] : nil;
            if (![accounts isKindOfClass:NSArray.class])
                return;
            view.accounts = accounts;
            view.automatic = [list[@"auto"] boolValue];
            [view recount];
            [view reload];
        });
    });
}
// Counting looks up every library item, so it runs at most every 15 seconds.
- (void)recount {
    NSTimeInterval now = NSProcessInfo.processInfo.systemUptime;
    BOOL current = ((NSArray *)self.counts[@"copied"]).count == self.accounts.count;
    if (self.counting || !self.accounts.count || (current && now - self.counted < 15) ||
        [PHPhotoLibrary authorizationStatusForAccessLevel:PHAccessLevelReadWrite] ==
            PHAuthorizationStatusNotDetermined)
        return;
    self.counting = YES;
    NSArray *accounts = self.accounts;
    __weak GSCopyController *weak = self;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_UTILITY, 0), ^{
        NSDictionary *counts = GSCopyCounts(accounts);
        dispatch_async(dispatch_get_main_queue(), ^{
            GSCopyController *view = weak;
            if (!view)
                return;
            view.counting = NO;
            view.counted = NSProcessInfo.processInfo.systemUptime;
            view.counts = counts;
            [view reload];
        });
    });
}
- (void)reload {
    if (!self.tableView.tracking && !self.tableView.dragging && !self.tableView.decelerating &&
        !self.presentedViewController)
        [self.tableView reloadData];
}
- (NSInteger)numberOfSectionsInTableView:(UITableView *)tableView {
    return 4;
}
- (NSInteger)tableView:(UITableView *)tableView numberOfRowsInSection:(NSInteger)section {
    // "Add account…" goes away at the core's limit of 10.
    if (section == GSCopyAccountsSection)
        return self.accounts.count + (self.accounts.count < 10);
    // The test, and its last result.
    return section == GSCopySourceSection && GSSourceTestReport() ? 2 : 1;
}
- (NSString *)tableView:(UITableView *)tableView titleForHeaderInSection:(NSInteger)section {
    if (section == GSCopySourceSection)
        return GSL(@"Photos only in Google Photos");
    return section == GSCopyAccountsSection ? GSL(@"Accounts that receive copies")
           : section == GSCopyNewSection    ? GSL(@"New photos and videos")
                                            : GSL(@"Photos already on this iPhone");
}
- (NSString *)tableView:(UITableView *)tableView titleForFooterInSection:(NSInteger)section {
    if (section == GSCopySourceSection)
        return GSL(@"A test before copying these is added. It reads the list of an account's "
                   @"photos and downloads up to three of them to check they are the originals. "
                   @"Nothing is uploaded or changed, and the sign-in is not saved. It can "
                   @"download several hundred MB, so use Wi-Fi.");
    if (section == GSCopyAccountsSection)
        return GSL(@"Copies are uploaded through Pixel in original quality and do not use the "
                   @"account's storage. Each account is signed in once; the sign-in stays on this "
                   @"iPhone until you remove the account here.");
    if (section == GSCopyNewSection)
        return GSL(@"Photos and videos taken after you turn this on are copied while Google "
                   @"Photos is open. Upload settings such as Wi-Fi only apply.");
    return GSL(@"Copies the photos and videos in this iPhone's library, including iCloud "
               @"Photos. Items that exist only in Google Photos are not copied, and neither are "
               @"albums, favourites or edits made in Google Photos. Deleting an item here does "
               @"not delete its copies.");
}
- (NSString *)statusOfAccount:(NSUInteger)index {
    NSDictionary *account = self.accounts[index];
    NSArray *copied = self.counts[@"copied"];
    NSMutableArray *parts = [NSMutableArray array];
    if (copied.count == self.accounts.count)
        [parts addObject:[NSString stringWithFormat:GSL(@"%lu of %lu on this iPhone copied"),
                                                    [copied[index] unsignedLongValue],
                                                    [self.counts[@"total"] unsignedLongValue]]];
    else
        [parts addObject:GSL(@"Loading…")];
    if ([account[@"waiting"] unsignedIntegerValue])
        [parts addObject:[NSString stringWithFormat:GSL(@"%lu uploading or waiting"),
                                                    [account[@"waiting"] unsignedLongValue]]];
    if ([account[@"failed"] unsignedIntegerValue])
        [parts addObject:[NSString stringWithFormat:GSL(@"%lu failed (see Problems)"),
                                                    [account[@"failed"] unsignedLongValue]]];
    return [parts componentsJoinedByString:@" · "];
}
// What the current or last pass of one kind (automatic or "Copy all") is doing.
- (NSString *)copyStatus:(BOOL)automatic {
    NSDictionary *s = GSCopySnapshot();
    if (!s[@"automatic"] || [s[@"automatic"] boolValue] != automatic)
        return nil;
    if (![s[@"running"] boolValue]) {
        if ([s[@"lastError"] isEqual:@"no_space"])
            return GSL(@"Stopped: not enough free space on this iPhone.");
        return [s[@"lastError"] isEqual:@"copy_failing"]
                   ? GSL(@"Copies to an account keep failing. Open Problems to retry them, or "
                         @"sign in to the account again.")
                   : nil;
    }
    if ([s[@"waiting"] boolValue])
        return GSL(@"Waiting for uploads to catch up, or for the upload conditions.");
    return [NSString
        stringWithFormat:GSL(@"Checked %lu of %lu · Queued %lu · Failed %lu"),
                         [s[@"checked"] unsignedLongValue], [s[@"total"] unsignedLongValue],
                         [s[@"queued"] unsignedLongValue], [s[@"failed"] unsignedLongValue]];
}
// A "Copy all" pass; automatic passes are stopped by their switch.
- (BOOL)copyingAll {
    NSDictionary *s = GSCopySnapshot();
    return [s[@"running"] boolValue] && ![s[@"automatic"] boolValue];
}
- (UITableViewCell *)tableView:(UITableView *)tableView cellForRowAtIndexPath:(NSIndexPath *)path {
    UITableViewCell *cell = [[UITableViewCell alloc] initWithStyle:UITableViewCellStyleSubtitle
                                                   reuseIdentifier:nil];
    cell.textLabel.numberOfLines = 0;
    cell.detailTextLabel.numberOfLines = 0;
    cell.detailTextLabel.textColor = UIColor.secondaryLabelColor;
    if (path.section == GSCopyAccountsSection) {
        if (path.row < (NSInteger)self.accounts.count) {
            cell.textLabel.text = self.accounts[path.row][@"email"];
            cell.detailTextLabel.text = [self statusOfAccount:path.row];
            cell.imageView.image = [UIImage systemImageNamed:@"person.crop.circle"];
        } else {
            cell.textLabel.text = self.signingIn ? GSL(@"Signing in…") : GSL(@"Add account…");
            cell.textLabel.textColor =
                self.signingIn ? UIColor.secondaryLabelColor : tableView.tintColor;
            cell.imageView.image = [UIImage systemImageNamed:@"plus.circle"];
        }
    } else if (path.section == GSCopyNewSection) {
        cell.textLabel.text = GSL(@"Copy new photos automatically");
        if (self.automatic)
            cell.detailTextLabel.text = [self copyStatus:YES];
        cell.imageView.image = [UIImage systemImageNamed:@"arrow.triangle.2.circlepath"];
        cell.selectionStyle = UITableViewCellSelectionStyleNone;
        UISwitch *toggle = [UISwitch new];
        toggle.on = self.automatic;
        toggle.enabled = self.accounts.count > 0;
        [toggle addTarget:self
                      action:@selector(automaticChanged:)
            forControlEvents:UIControlEventValueChanged];
        cell.accessoryView = toggle;
    } else if (path.section == GSCopySourceSection) {
        if (path.row == 1) {
            cell.textLabel.text = GSL(@"Test result");
            cell.imageView.image = [UIImage systemImageNamed:@"doc.text"];
            cell.accessoryType = UITableViewCellAccessoryDisclosureIndicator;
        } else {
            BOOL running = GSSourceTestRunning();
            cell.textLabel.text =
                running ? GSL(@"Stop the test") : GSL(@"Test an account's photos…");
            cell.textLabel.textColor = running ? UIColor.systemRedColor : tableView.tintColor;
            cell.detailTextLabel.text = running ? self.testing : nil;
            cell.imageView.image =
                [UIImage systemImageNamed:running ? @"stop.circle" : @"icloud.and.arrow.down"];
        }
    } else {
        BOOL running = [self copyingAll];
        cell.textLabel.text = running ? GSL(@"Stop copying") : GSL(@"Copy all photos and videos");
        cell.textLabel.textColor = !self.accounts.count ? UIColor.secondaryLabelColor
                                   : running            ? UIColor.systemRedColor
                                                        : tableView.tintColor;
        cell.detailTextLabel.text = [self copyStatus:NO];
        cell.imageView.image =
            [UIImage systemImageNamed:running ? @"stop.circle" : @"person.2.circle"];
    }
    return cell;
}
- (void)tableView:(UITableView *)tableView didSelectRowAtIndexPath:(NSIndexPath *)path {
    [tableView deselectRowAtIndexPath:path animated:YES];
    if (path.section == GSCopyAccountsSection) {
        if (path.row < (NSInteger)self.accounts.count)
            [self removeAccount:self.accounts[path.row] path:path];
        else if (!self.signingIn)
            [self addAccount];
        return;
    }
    if (path.section == GSCopySourceSection) {
        if (path.row == 1) {
            [self.navigationController pushViewController:[GSSourceReportController new]
                                                 animated:YES];
        } else if (GSSourceTestRunning()) {
            GSSourceTestStop();
        } else if (!self.signingIn) {
            [self testAccount];
        }
        return;
    }
    if (path.section != GSCopyAllSection || !self.accounts.count)
        return;
    if ([self copyingAll])
        [self stop:path];
    else
        [self copyAll];
}
- (void)show:(UIAlertController *)alert at:(NSIndexPath *)path {
    if (alert.popoverPresentationController) {
        UITableViewCell *cell = [self.tableView cellForRowAtIndexPath:path];
        alert.popoverPresentationController.sourceView = cell ?: self.view;
        alert.popoverPresentationController.sourceRect = (cell ?: self.view).bounds;
    }
    [self presentViewController:alert animated:YES completion:nil];
}
- (void)message:(NSString *)message {
    UIAlertController *alert =
        [UIAlertController alertControllerWithTitle:GSL(@"Copy to other accounts")
                                            message:message
                                     preferredStyle:UIAlertControllerStyleAlert];
    [alert addAction:[UIAlertAction actionWithTitle:GSL(@"OK")
                                              style:UIAlertActionStyleCancel
                                            handler:nil]];
    [self presentViewController:alert animated:YES completion:nil];
}
- (void)addAccount {
    UIAlertController *ask = [UIAlertController
        alertControllerWithTitle:GSL(@"Add account")
                         message:GSL(@"Sign in to the Google account that should receive copies. "
                                     @"Pixel keeps that sign-in on this iPhone, which gives it "
                                     @"full access to that account.")
                  preferredStyle:UIAlertControllerStyleAlert];
    [ask addAction:[UIAlertAction actionWithTitle:GSL(@"Cancel")
                                            style:UIAlertActionStyleCancel
                                          handler:nil]];
    __weak GSCopyController *weak = self;
    [ask addAction:[UIAlertAction actionWithTitle:GSL(@"Sign in")
                                            style:UIAlertActionStyleDefault
                                          handler:^(UIAlertAction *action) {
                                              [weak signIn];
                                          }]];
    [self presentViewController:ask animated:YES completion:nil];
}
- (void)testAccount {
    UIAlertController *ask = [UIAlertController
        alertControllerWithTitle:GSL(@"Test an account's photos…")
                         message:GSL(@"Sign in to the Google account that holds the photos you "
                                     @"want to copy. Keep Google Photos open until the result "
                                     @"appears.")
                  preferredStyle:UIAlertControllerStyleAlert];
    [ask addAction:[UIAlertAction actionWithTitle:GSL(@"Cancel")
                                            style:UIAlertActionStyleCancel
                                          handler:nil]];
    __weak GSCopyController *weak = self;
    [ask addAction:[UIAlertAction actionWithTitle:GSL(@"Sign in")
                                            style:UIAlertActionStyleDefault
                                          handler:^(UIAlertAction *action) {
                                              [weak signInThen:^(NSString *token) {
                                                  if (!GSSourceTestStart(token))
                                                      [weak message:GSL(@"The test could not "
                                                                        @"start. Check the free "
                                                                        @"space on this iPhone.")];
                                                  [weak.tableView reloadData];
                                              }];
                                          }]];
    [self presentViewController:ask animated:YES completion:nil];
}
- (void)signIn {
    __weak GSCopyController *weak = self;
    [self signInThen:^(NSString *token) {
        [weak finishSignIn:token];
    }];
}
- (void)signInThen:(void (^)(NSString *token))then {
    GSCopySignInController *web = [GSCopySignInController new];
    web.token = then;
    UINavigationController *navigation =
        [[UINavigationController alloc] initWithRootViewController:web];
    [self presentViewController:navigation animated:YES completion:nil];
}
- (void)finishSignIn:(NSString *)token {
    self.signingIn = YES;
    [self.tableView reloadData];
    __weak GSCopyController *weak = self;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        NSError *error = nil;
        NSDictionary *reply = GSRequest(@{@"op" : @"copy_add", @"secret" : token}, &error);
        NSString *word = error.userInfo[@"GSCoreError"];
        dispatch_async(dispatch_get_main_queue(), ^{
            GSCopyController *view = weak;
            if (!view)
                return;
            view.signingIn = NO;
            view.counted = 0;
            [view.tableView reloadData];
            [view refresh];
            if (reply)
                return;
            [view message:[word isEqual:@"copy_self"]
                              ? GSL(@"This is the account Google Photos backs up to. Sign in to "
                                    @"a different account to receive copies.")
                              : GSL(@"Google did not accept the sign-in. Check the connection and "
                                    @"try again.")];
        });
    });
}
- (void)removeAccount:(NSDictionary *)account path:(NSIndexPath *)path {
    NSString *email = account[@"email"];
    UIAlertController *sheet = [UIAlertController
        alertControllerWithTitle:email
                         message:GSL(@"Stop copying to this account and delete its sign-in from "
                                     @"this iPhone? Photos already copied stay in the account.")
                  preferredStyle:UIAlertControllerStyleActionSheet];
    __weak GSCopyController *weak = self;
    // Renews an expired or revoked sign-in without removing the account.
    [sheet addAction:[UIAlertAction actionWithTitle:GSL(@"Sign in")
                                              style:UIAlertActionStyleDefault
                                            handler:^(UIAlertAction *action) {
                                                [weak signIn];
                                            }]];
    [sheet addAction:[UIAlertAction
                         actionWithTitle:GSL(@"Remove account")
                                   style:UIAlertActionStyleDestructive
                                 handler:^(UIAlertAction *action) {
                                     GSCopyStop();
                                     [weak
                                         send:@{@"op" : @"copy_remove", @"account" : email ?: @""}];
                                 }]];
    [sheet addAction:[UIAlertAction actionWithTitle:GSL(@"Cancel")
                                              style:UIAlertActionStyleCancel
                                            handler:nil]];
    [self show:sheet at:path];
}
- (void)send:(NSDictionary *)request {
    __weak GSCopyController *weak = self;
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        NSError *error = nil;
        NSDictionary *reply = GSRequest(request, &error);
        dispatch_async(dispatch_get_main_queue(), ^{
            GSCopyController *view = weak;
            if (!view)
                return;
            view.counted = 0;
            [view refresh];
            if (!reply)
                [view message:error.localizedDescription ?: GSL(@"Copy failed. Try again.")];
            else if ([request[@"op"] isEqual:@"copy_settings"])
                GSCopyCheck();
        });
    });
}
// Asks for photo access before reading the library.
- (void)withPhotoAccess:(void (^)(void))block {
    __weak GSCopyController *weak = self;
    [PHPhotoLibrary
        requestAuthorizationForAccessLevel:PHAccessLevelReadWrite
                                   handler:^(PHAuthorizationStatus status) {
                                       dispatch_async(dispatch_get_main_queue(), ^{
                                           if (status == PHAuthorizationStatusAuthorized ||
                                               status == PHAuthorizationStatusLimited)
                                               block();
                                           else
                                               [weak message:GSL(@"Allow access to your photo "
                                                                 @"library.")];
                                       });
                                   }];
}
- (void)automaticChanged:(UISwitch *)toggle {
    BOOL on = toggle.on;
    NSDictionary *request = @{
        @"op" : @"copy_settings",
        @"confirm" : on ? @YES : @NO,
        @"timestamp" : @((long long)NSDate.date.timeIntervalSince1970)
    };
    self.automatic = on;
    if (!on) {
        if ([GSCopySnapshot()[@"automatic"] boolValue])
            GSCopyStop();
        [self send:request];
        return;
    }
    __weak GSCopyController *weak = self;
    [self withPhotoAccess:^{
        [weak send:request];
    }];
}
- (void)copyAll {
    __weak GSCopyController *weak = self;
    [self withPhotoAccess:^{
        GSCopyController *view = weak;
        if (!view)
            return;
        UIAlertController *ask = [UIAlertController
            alertControllerWithTitle:GSL(@"Copy all photos and videos")
                             message:GSL(@"Upload every photo and video on this iPhone to each "
                                         @"account that receives copies? Items already copied are "
                                         @"skipped. Keep Google Photos open.")
                      preferredStyle:UIAlertControllerStyleAlert];
        [ask addAction:[UIAlertAction actionWithTitle:GSL(@"Cancel")
                                                style:UIAlertActionStyleCancel
                                              handler:nil]];
        [ask addAction:[UIAlertAction actionWithTitle:GSL(@"Upload")
                                                style:UIAlertActionStyleDefault
                                              handler:^(UIAlertAction *action) {
                                                  if (!GSCopyStart(nil))
                                                      [weak message:GSL(@"Wait for the operation "
                                                                        @"to finish, then retry.")];
                                                  [weak.tableView reloadData];
                                              }]];
        [view presentViewController:ask animated:YES completion:nil];
    }];
}
- (void)stop:(NSIndexPath *)path {
    UIAlertController *sheet =
        [UIAlertController alertControllerWithTitle:GSL(@"Stop copying")
                                            message:nil
                                     preferredStyle:UIAlertControllerStyleActionSheet];
    __weak GSCopyController *weak = self;
    [sheet addAction:[UIAlertAction actionWithTitle:GSL(@"Stop, keep queued uploads")
                                              style:UIAlertActionStyleDefault
                                            handler:^(UIAlertAction *action) {
                                                GSCopyStop();
                                                [weak.tableView reloadData];
                                            }]];
    [sheet addAction:[UIAlertAction actionWithTitle:GSL(@"Stop and cancel queued copies")
                                              style:UIAlertActionStyleDestructive
                                            handler:^(UIAlertAction *action) {
                                                GSCopyStop();
                                                [weak send:@{@"op" : @"copy_cancel"}];
                                            }]];
    [sheet addAction:[UIAlertAction actionWithTitle:GSL(@"Cancel")
                                              style:UIAlertActionStyleCancel
                                            handler:nil]];
    [self show:sheet at:path];
}
@end
