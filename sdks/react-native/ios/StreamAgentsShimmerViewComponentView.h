#import <UIKit/UIKit.h>

#ifdef RCT_NEW_ARCH_ENABLED
#import <React/RCTViewComponentView.h>
#endif

#ifndef StreamAgentsShimmerViewComponentView_h
#define StreamAgentsShimmerViewComponentView_h

NS_ASSUME_NONNULL_BEGIN

@interface StreamAgentsShimmerViewComponentView :
#ifdef RCT_NEW_ARCH_ENABLED
    RCTViewComponentView
#else
    UIView
#endif
@end

NS_ASSUME_NONNULL_END

#endif /* StreamAgentsShimmerViewComponentView_h */
