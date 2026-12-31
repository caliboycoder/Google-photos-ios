// Google's Embedded Setup sign-in in a private web view. Prints the "oauth_token" cookie
// Google sets after the terms are accepted and exits; gpcopy exchanges it for a sign-in.
// Flow adapted from g8row/PhotosBackup (MIT).
// GPCOPY_SIGNIN_CHECK=1: only load the page without a window and report that it loaded.
#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>

@interface Signin : NSObject <NSApplicationDelegate, NSWindowDelegate, WKNavigationDelegate>
@property (nonatomic, strong) WKWebView *web;
@property (nonatomic, strong) NSWindow *window;
@property (nonatomic) BOOL check;
@end

@implementation Signin
- (void)applicationDidFinishLaunching:(NSNotification *)note {
    WKWebViewConfiguration *configuration = [WKWebViewConfiguration new];
    // Nothing of this sign-in is kept.
    configuration.websiteDataStore = WKWebsiteDataStore.nonPersistentDataStore;
    self.web = [[WKWebView alloc] initWithFrame:NSMakeRect(0, 0, 480, 720)
                                  configuration:configuration];
    self.web.navigationDelegate = self;
    self.web.customUserAgent = @"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) "
                               @"AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 "
                               @"Mobile/15E148 Safari/604.1";
    [self.web loadRequest:[NSURLRequest
                              requestWithURL:[NSURL URLWithString:@"https://accounts.google.com/"
                                                                  @"EmbeddedSetup"]]];
    if (self.check)
        return;
    self.window =
        [[NSWindow alloc] initWithContentRect:self.web.frame
                                    styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
                                              NSWindowStyleMaskResizable
                                      backing:NSBackingStoreBuffered
                                        defer:NO];
    self.window.title = @"Sign in for Pixel copy";
    self.window.contentView = self.web;
    self.window.delegate = self;
    [self.window center];
    [self.window makeKeyAndOrderFront:nil];
    [NSApp activateIgnoringOtherApps:YES];
    [NSTimer scheduledTimerWithTimeInterval:0.6
                                    repeats:YES
                                      block:^(NSTimer *timer) {
                                          [self look];
                                      }];
}
- (void)webView:(WKWebView *)webView didFinishNavigation:(WKNavigation *)navigation {
    if (self.check) {
        fprintf(stderr, "loaded %s\n", webView.URL.host.UTF8String);
        exit(0);
    }
}
- (void)webView:(WKWebView *)webView
    didFailProvisionalNavigation:(WKNavigation *)navigation
                       withError:(NSError *)error {
    fprintf(stderr, "The sign-in page did not load: %s\n", error.localizedDescription.UTF8String);
    exit(1);
}
- (void)look {
    [self.web.configuration.websiteDataStore.httpCookieStore
        getAllCookies:^(NSArray<NSHTTPCookie *> *cookies) {
            for (NSHTTPCookie *cookie in cookies)
                if ([cookie.name isEqual:@"oauth_token"] &&
                    [cookie.domain containsString:@"accounts.google.com"] && cookie.value.length) {
                    printf("%s\n", cookie.value.UTF8String);
                    exit(0);
                }
        }];
}
- (void)windowWillClose:(NSNotification *)note {
    exit(1);
}
@end

// Without an Edit menu, paste and the other editing keys do nothing in the page.
static void AddMenu(void) {
    NSMenu *bar = [NSMenu new], *edit = [[NSMenu alloc] initWithTitle:@"Edit"];
    [bar addItem:[NSMenuItem new]];
    NSMenuItem *holder = [NSMenuItem new];
    [bar addItem:holder];
    holder.submenu = edit;
    [edit addItemWithTitle:@"Cut" action:@selector(cut:) keyEquivalent:@"x"];
    [edit addItemWithTitle:@"Copy" action:@selector(copy:) keyEquivalent:@"c"];
    [edit addItemWithTitle:@"Paste" action:@selector(paste:) keyEquivalent:@"v"];
    [edit addItemWithTitle:@"Select All" action:@selector(selectAll:) keyEquivalent:@"a"];
    NSApp.mainMenu = bar;
}

int main(void) {
    @autoreleasepool {
        [NSApplication sharedApplication];
        static Signin *delegate;
        delegate = [Signin new];
        delegate.check = getenv("GPCOPY_SIGNIN_CHECK") != NULL;
        [NSApp setActivationPolicy:delegate.check ? NSApplicationActivationPolicyProhibited
                                                  : NSApplicationActivationPolicyRegular];
        AddMenu();
        NSApp.delegate = delegate;
        [NSApp run];
    }
    return 1;
}
