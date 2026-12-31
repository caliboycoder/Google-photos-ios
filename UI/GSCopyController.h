#pragma once
#import "GSLibraryTools.h"
// "Copy to other accounts": the accounts that receive copies, automatic copying of new
// photos and videos, and copying the whole library on this iPhone (Media/GSCopySync).
@interface GSCopyController : GSLibraryTableController
@end
// Google's Embedded Setup sign-in in a private web view; token gets what the core
// exchanges for a sign-in.
@interface GSCopySignInController : UIViewController
@property (nonatomic, copy) void (^token)(NSString *token);
@end
