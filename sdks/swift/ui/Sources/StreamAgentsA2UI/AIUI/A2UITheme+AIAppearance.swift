//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamAgentsUI
import SwiftUI

@available(iOS 15.0, macOS 12.0, *)
public extension A2UITheme {
    /// The theme of StreamAgentsUI's `appearance`, so a reply's A2UI looks like the rest of its
    /// conversation: its accent, text and surface colors, its fonts, its spacing, its corners and
    /// its shadows.
    @MainActor
    init(appearance: AIAppearance) {
        let colors = appearance.tokens.colors
        let fonts = appearance.tokens.fonts
        let layout = appearance.tokens.layout
        self.init(
            accent: Color(colors.accentPrimary),
            onAccent: Color(colors.textOnAccent),
            text: Color(colors.textPrimary),
            secondaryText: Color(colors.textSecondary),
            surface: Color(colors.backgroundCoreElevation1),
            subtleSurface: Color(colors.backgroundCoreOnElevation),
            border: Color(colors.borderCoreDefault),
            error: Color(colors.accentError),
            warning: Color(colors.accentWarning),
            body: fonts.body,
            caption: fonts.caption1,
            label: fonts.subheadline,
            headings: [
                fonts.title.weight(.bold),
                fonts.title2.weight(.bold),
                fonts.title3.weight(.semibold),
                fonts.headlineBold,
                fonts.headline,
                fonts.subheadlineBold
            ],
            cornerRadius: layout.radiusXl,
            buttonCornerRadius: layout.buttonRadiusMd,
            controlCornerRadius: layout.inputRadiusTextInput
        )
        spacing.xxs = layout.spacingXxxs
        spacing.xs = layout.spacingXxs
        spacing.s = layout.spacingXs
        spacing.m = layout.spacingSm
        spacing.l = layout.spacingMd
        buttonHorizontalPadding = layout.buttonPaddingXWithLabelMd
        buttonVerticalPadding = layout.buttonPaddingYMd
        cardShadow = Shadow(elevation1: layout)
    }
}

@available(iOS 15.0, macOS 12.0, *)
extension A2UITheme.Shadow {
    // The first elevation of `layout`, which raises StreamAgentsUI's cards. Its light and dark
    // shadows differ only in their color.
    init(elevation1 layout: DesignSystemTokens.Layout) {
        let light = layout.lightElevation1
        let dark = layout.darkElevation1
        self.init(
            color: Color(UIColor { $0.userInterfaceStyle == .dark ? dark.color : light.color }),
            radius: light.blur / 2,
            x: light.x,
            y: light.y
        )
    }
}
