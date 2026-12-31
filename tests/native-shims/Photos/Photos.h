#import <Foundation/Foundation.h>
@class PHFetchResult<__covariant ObjectType>;
typedef NS_ENUM(NSInteger, PHAssetMediaType) {
    PHAssetMediaTypeUnknown = 0,
    PHAssetMediaTypeImage = 1,
    PHAssetMediaTypeVideo = 2
};
typedef NS_OPTIONS(NSUInteger, PHAssetMediaSubtype) {
    PHAssetMediaSubtypeNone = 0,
    PHAssetMediaSubtypePhotoLive = 1 << 3
};
typedef NS_ENUM(NSInteger, PHAssetResourceType) {
    PHAssetResourceTypePhoto = 1,
    PHAssetResourceTypeVideo = 2,
    PHAssetResourceTypeAlternatePhoto = 4,
    PHAssetResourceTypeFullSizePhoto = 5,
    PHAssetResourceTypeFullSizeVideo = 6,
    PHAssetResourceTypePairedVideo = 9,
    PHAssetResourceTypeFullSizePairedVideo = 10
};
@interface PHFetchOptions : NSObject
@property (nonatomic, copy) NSArray<NSSortDescriptor *> *sortDescriptors;
@property (nonatomic, strong) NSPredicate *predicate;
@end
@interface PHAsset : NSObject
@property (nonatomic, copy) NSString *localIdentifier;
@property (nonatomic, strong) NSDate *creationDate;
@property (nonatomic, strong) NSDate *modificationDate;
@property (nonatomic) PHAssetMediaType mediaType;
@property (nonatomic) PHAssetMediaSubtype mediaSubtypes;
+ (PHFetchResult *)fetchAssetsWithLocalIdentifiers:(NSArray *)identifiers options:(id)options;
+ (PHFetchResult<PHAsset *> *)fetchAssetsWithOptions:(PHFetchOptions *)options;
@end
@interface PHAssetResource : NSObject
@property (nonatomic) PHAssetResourceType type;
@property (nonatomic, copy) NSString *originalFilename;
@property (nonatomic, copy) NSString *uniformTypeIdentifier;
+ (NSArray<PHAssetResource *> *)assetResourcesForAsset:(PHAsset *)asset;
@end
@interface PHAssetResourceRequestOptions : NSObject
@property (nonatomic) BOOL networkAccessAllowed;
@property (nonatomic, copy) void (^progressHandler)(double progress);
@end
@interface PHAssetResourceManager : NSObject
+ (instancetype)defaultManager;
- (void)writeDataForAssetResource:(PHAssetResource *)resource
                           toFile:(NSURL *)url
                          options:(PHAssetResourceRequestOptions *)options
                completionHandler:(void (^)(NSError *))completion;
@end
@interface PHFetchResult<__covariant ObjectType> : NSObject
@property (nonatomic, readonly) NSUInteger count;
- (NSArray<ObjectType> *)objectsAtIndexes:(NSIndexSet *)indexes;
- (void)enumerateObjectsUsingBlock:(void (^)(ObjectType, NSUInteger, BOOL *))block;
@end
