import Foundation

/// The colors of a theme. Every entry may differ between light and dark
/// appearance; `onAccent` / `onError` are chosen for contrast by the theme.
public struct GGIDPalette: Sendable, Hashable, Codable {
    /// Page background.
    public var background: GGIDColor
    /// Second stop of the page gradient / hero pane fill.
    public var backgroundAlt: GGIDColor
    /// Card fill.
    public var surface: GGIDColor
    /// Inputs, menus, secondary panels.
    public var surfaceElevated: GGIDColor
    public var textPrimary: GGIDColor
    public var textSecondary: GGIDColor
    public var textTertiary: GGIDColor
    /// Brand / action color.
    public var accent: GGIDColor
    /// Second stop of gradients, used together with `accent`.
    public var accentSecondary: GGIDColor
    /// Text and glyphs on `accent`.
    public var onAccent: GGIDColor
    /// Tinted background for highlighted rows and chips.
    public var accentSoft: GGIDColor
    public var error: GGIDColor
    public var errorSoft: GGIDColor
    public var success: GGIDColor
    public var successSoft: GGIDColor
    public var border: GGIDColor
    /// Hover / pressed overlay for list rows and buttons (alpha color).
    public var hover: GGIDColor

    public init(background: GGIDColor, backgroundAlt: GGIDColor, surface: GGIDColor, surfaceElevated: GGIDColor,
                textPrimary: GGIDColor, textSecondary: GGIDColor, textTertiary: GGIDColor, accent: GGIDColor,
                accentSecondary: GGIDColor, onAccent: GGIDColor, accentSoft: GGIDColor, error: GGIDColor,
                errorSoft: GGIDColor, success: GGIDColor, successSoft: GGIDColor, border: GGIDColor, hover: GGIDColor) {
        self.background = background
        self.backgroundAlt = backgroundAlt
        self.surface = surface
        self.surfaceElevated = surfaceElevated
        self.textPrimary = textPrimary
        self.textSecondary = textSecondary
        self.textTertiary = textTertiary
        self.accent = accent
        self.accentSecondary = accentSecondary
        self.onAccent = onAccent
        self.accentSoft = accentSoft
        self.error = error
        self.errorSoft = errorSoft
        self.success = success
        self.successSoft = successSoft
        self.border = border
        self.hover = hover
    }

    /// Dark surfaces / light text in both appearances.
    public var isDarkInLightMode: Bool {
        GGIDColorComponents(background, dark: false).isLight == false
    }
}

/// Light / dark preference of a theme.
public enum GGIDAppearance: String, Sendable, Codable, CaseIterable {
    case system, light, dark

    public var displayName: String {
        switch self {
        case .system: "System"
        case .light: "Light"
        case .dark: "Dark"
        }
    }
}

/// A complete look for the UI kit: colors, type, metrics, brand and
/// appearance. A value type - copy it, mutate it, encode it to JSON.
public struct GGIDTheme: Sendable, Hashable, Codable, Identifiable {
    /// Stable key, also used to persist the user's choice.
    public var id: String
    public var displayName: String
    public var palette: GGIDPalette
    public var typography: GGIDTypography
    public var metrics: GGIDMetrics
    public var brand: GGIDBrand
    public var appearance: GGIDAppearance

    public init(id: String, displayName: String, palette: GGIDPalette, typography: GGIDTypography = .system,
                metrics: GGIDMetrics = .standard, brand: GGIDBrand, appearance: GGIDAppearance = .system) {
        self.id = id
        self.displayName = displayName
        self.palette = palette
        self.typography = typography
        self.metrics = metrics
        self.brand = brand
        self.appearance = appearance
    }

    public func with(brand: GGIDBrand) -> GGIDTheme {
        var copy = self
        copy.brand = brand
        return copy
    }

    public func with(appearance: GGIDAppearance) -> GGIDTheme {
        var copy = self
        copy.appearance = appearance
        return copy
    }

    // MARK: - Built-in themes

    /// VirtualCourt: midnight navy and gold, serif headings. Premium, legal.
    public static let virtualCourt = GGIDTheme(
        id: "virtualcourt", displayName: "Courtroom",
        palette: GGIDPalette(
            background: GGIDColor(light: 0xF5F1E8, dark: 0x0A0F1E),
            backgroundAlt: GGIDColor(light: 0xE9E1CF, dark: 0x131A30),
            surface: GGIDColor(light: 0xFFFDF8, dark: 0x10172A),
            surfaceElevated: GGIDColor(light: 0xF7F2E7, dark: 0x182138),
            textPrimary: GGIDColor(light: 0x14161C, dark: 0xF3EFE4),
            textSecondary: GGIDColor(light: 0x5B5D66, dark: 0xA8ADBB),
            textTertiary: GGIDColor(light: 0x8B8C93, dark: 0x6E7487),
            accent: GGIDColor(light: 0x9A7728, dark: 0xD9B86A),
            accentSecondary: GGIDColor(light: 0xC29A3C, dark: 0xF1D58E),
            onAccent: GGIDColor(light: 0xFFFFFF, dark: 0x1A1406),
            accentSoft: GGIDColor(light: 0xF1E6CB, dark: 0x2B2614),
            error: GGIDColor(light: 0xB42318, dark: 0xF97066),
            errorSoft: GGIDColor(light: 0xFDECEA, dark: 0x3A1E1E),
            success: GGIDColor(light: 0x1E7A4F, dark: 0x5BD79A),
            successSoft: GGIDColor(light: 0xE6F5EC, dark: 0x163126),
            border: GGIDColor(light: 0xE2DAC8, dark: 0x27304A),
            hover: GGIDColor(0xFFFFFF, opacity: 0.08)),
        typography: .editorial,
        brand: GGIDBrand(name: "VirtualCourt", tagline: "Hearings, filings and decisions in one secure place.", mark: .scales))

    /// Porcelain: warm white, forest green, rounded shapes. Quiet luxury.
    public static let porcelain = GGIDTheme(
        id: "porcelain", displayName: "Porcelain",
        palette: GGIDPalette(
            background: GGIDColor(light: 0xFBFBF8, dark: 0x101312),
            backgroundAlt: GGIDColor(light: 0xEFF3EE, dark: 0x16201C),
            surface: GGIDColor(light: 0xFFFFFF, dark: 0x171D1A),
            surfaceElevated: GGIDColor(light: 0xF3F5F1, dark: 0x1F2723),
            textPrimary: GGIDColor(light: 0x15201B, dark: 0xECF1EE),
            textSecondary: GGIDColor(light: 0x5E6B64, dark: 0x9FAFA7),
            textTertiary: GGIDColor(light: 0x8D9992, dark: 0x6F7D76),
            accent: GGIDColor(light: 0x1F5F4A, dark: 0x7AD7B0),
            accentSecondary: GGIDColor(light: 0x2E8A69, dark: 0xB2E9CF),
            onAccent: GGIDColor(light: 0xFFFFFF, dark: 0x08201A),
            accentSoft: GGIDColor(light: 0xE3F1EA, dark: 0x16332A),
            error: GGIDColor(light: 0xB3261E, dark: 0xF28B82),
            errorSoft: GGIDColor(light: 0xFBEDEB, dark: 0x3A1D1C),
            success: GGIDColor(light: 0x1F5F4A, dark: 0x7AD7B0),
            successSoft: GGIDColor(light: 0xE3F1EA, dark: 0x16332A),
            border: GGIDColor(light: 0xE1E7E2, dark: 0x26302B),
            hover: GGIDColor(0x1F5F4A, opacity: 0.07)),
        typography: .rounded,
        metrics: .soft,
        brand: GGIDBrand(name: "GGID", tagline: "One account. Every service.", mark: .rings))

    /// Noir: black and white with a crimson accent. Editorial and bold.
    public static let noir = GGIDTheme(
        id: "noir", displayName: "Noir",
        palette: GGIDPalette(
            background: GGIDColor(light: 0xFFFFFF, dark: 0x090909),
            backgroundAlt: GGIDColor(light: 0xF2F2F2, dark: 0x141414),
            surface: GGIDColor(light: 0xFFFFFF, dark: 0x111111),
            surfaceElevated: GGIDColor(light: 0xF6F6F6, dark: 0x1B1B1B),
            textPrimary: GGIDColor(light: 0x0A0A0A, dark: 0xF5F5F5),
            textSecondary: GGIDColor(light: 0x5C5C5C, dark: 0xA3A3A3),
            textTertiary: GGIDColor(light: 0x8C8C8C, dark: 0x707070),
            accent: GGIDColor(light: 0xD7263D, dark: 0xFF5A6E),
            accentSecondary: GGIDColor(light: 0xA81B2F, dark: 0xD7263D),
            onAccent: GGIDColor(0xFFFFFF),
            accentSoft: GGIDColor(light: 0xFCE8EB, dark: 0x3A1419),
            error: GGIDColor(light: 0xB42318, dark: 0xFF5A6E),
            errorSoft: GGIDColor(light: 0xFDECEA, dark: 0x3A1A1E),
            success: GGIDColor(light: 0x1B7F4D, dark: 0x4ADE80),
            successSoft: GGIDColor(light: 0xE6F6EC, dark: 0x14301F),
            border: GGIDColor(light: 0xE4E4E4, dark: 0x262626),
            hover: GGIDColor(0x000000, opacity: 0.06)),
        metrics: .sharp,
        brand: GGIDBrand(name: "GGID", tagline: "Identity, without noise.", mark: .shield))

    /// Aurora: deep slate with teal and violet. Technology, calm.
    public static let aurora = GGIDTheme(
        id: "aurora", displayName: "Aurora",
        palette: GGIDPalette(
            background: GGIDColor(light: 0xF1F5FB, dark: 0x0B1220),
            backgroundAlt: GGIDColor(light: 0xE3ECF7, dark: 0x101A30),
            surface: GGIDColor(light: 0xFFFFFF, dark: 0x121C31),
            surfaceElevated: GGIDColor(light: 0xF3F6FB, dark: 0x19243D),
            textPrimary: GGIDColor(light: 0x0F1728, dark: 0xE9EEF8),
            textSecondary: GGIDColor(light: 0x566177, dark: 0x9AA6BD),
            textTertiary: GGIDColor(light: 0x8590A3, dark: 0x6B768D),
            accent: GGIDColor(light: 0x0E7C9C, dark: 0x38C6E8),
            accentSecondary: GGIDColor(light: 0x6D4BD6, dark: 0x9D7CFF),
            onAccent: GGIDColor(light: 0xFFFFFF, dark: 0x06131A),
            accentSoft: GGIDColor(light: 0xE0F3F8, dark: 0x143039),
            error: GGIDColor(light: 0xC0262D, dark: 0xFB7185),
            errorSoft: GGIDColor(light: 0xFDECEE, dark: 0x3B1A22),
            success: GGIDColor(light: 0x15803D, dark: 0x4ADE80),
            successSoft: GGIDColor(light: 0xE5F6EA, dark: 0x15301F),
            border: GGIDColor(light: 0xDCE4F0, dark: 0x223050),
            hover: GGIDColor(0xFFFFFF, opacity: 0.08)),
        metrics: GGIDMetrics(cardStyle: .glass, backgroundMotion: 1.4),
        brand: GGIDBrand(name: "GGID", tagline: "Sign in to your workspace.", mark: .rings))

    /// Sandstone: warm beige, espresso text, terracotta accent.
    public static let sandstone = GGIDTheme(
        id: "sandstone", displayName: "Sandstone",
        palette: GGIDPalette(
            background: GGIDColor(light: 0xF6EFE4, dark: 0x1A1511),
            backgroundAlt: GGIDColor(light: 0xEBDFCD, dark: 0x241C16),
            surface: GGIDColor(light: 0xFFFBF5, dark: 0x211A15),
            surfaceElevated: GGIDColor(light: 0xF5ECDD, dark: 0x2C241D),
            textPrimary: GGIDColor(light: 0x2A2118, dark: 0xF2E9DC),
            textSecondary: GGIDColor(light: 0x6B5E50, dark: 0xB5A898),
            textTertiary: GGIDColor(light: 0x94867A, dark: 0x7E7267),
            accent: GGIDColor(light: 0xB2543A, dark: 0xE68A6E),
            accentSecondary: GGIDColor(light: 0xD07A4A, dark: 0xF2A97C),
            onAccent: GGIDColor(light: 0xFFF8F2, dark: 0x1F0F08),
            accentSoft: GGIDColor(light: 0xF6E2D8, dark: 0x3A2218),
            error: GGIDColor(light: 0xB42318, dark: 0xF97066),
            errorSoft: GGIDColor(light: 0xFBE7E4, dark: 0x3A1C1A),
            success: GGIDColor(light: 0x3F6B2E, dark: 0x8BD06A),
            successSoft: GGIDColor(light: 0xE9F2E2, dark: 0x1E2E17),
            border: GGIDColor(light: 0xE4D6C2, dark: 0x3A2F26),
            hover: GGIDColor(0xB2543A, opacity: 0.07)),
        typography: .editorial,
        brand: GGIDBrand(name: "GGID", tagline: "Welcome back.", mark: .monogram("GG")))

    /// Ocean: clean white and cobalt. Corporate, trustworthy.
    public static let ocean = GGIDTheme(
        id: "ocean", displayName: "Ocean",
        palette: GGIDPalette(
            background: GGIDColor(light: 0xF6F9FF, dark: 0x0A1424),
            backgroundAlt: GGIDColor(light: 0xE6EEFB, dark: 0x101E36),
            surface: GGIDColor(light: 0xFFFFFF, dark: 0x0F1A2E),
            surfaceElevated: GGIDColor(light: 0xF0F4FB, dark: 0x17253E),
            textPrimary: GGIDColor(light: 0x0F1B2D, dark: 0xEAF0F9),
            textSecondary: GGIDColor(light: 0x55657A, dark: 0x9DAEC4),
            textTertiary: GGIDColor(light: 0x8492A5, dark: 0x6E7D92),
            accent: GGIDColor(light: 0x1D4ED8, dark: 0x6AA2FF),
            accentSecondary: GGIDColor(light: 0x2563EB, dark: 0x3B82F6),
            onAccent: GGIDColor(light: 0xFFFFFF, dark: 0x061229),
            accentSoft: GGIDColor(light: 0xE3ECFD, dark: 0x142542),
            error: GGIDColor(light: 0xB42318, dark: 0xF97066),
            errorSoft: GGIDColor(light: 0xFDECEA, dark: 0x3A1E1E),
            success: GGIDColor(light: 0x1B7F4D, dark: 0x4ADE80),
            successSoft: GGIDColor(light: 0xE6F6EC, dark: 0x14301F),
            border: GGIDColor(light: 0xDCE5F2, dark: 0x1F3050),
            hover: GGIDColor(0x1D4ED8, opacity: 0.06)),
        brand: GGIDBrand(name: "GGID", tagline: "Secure access to your organization.", mark: .shield))

    /// All built-in themes, in picker order.
    public static let builtIn: [GGIDTheme] = [.virtualCourt, .porcelain, .noir, .aurora, .sandstone, .ocean]

    /// A theme built programmatically (e.g. from a remote config).
    public static func custom(id: String, displayName: String, palette: GGIDPalette, typography: GGIDTypography = .system,
                              metrics: GGIDMetrics = .standard, brand: GGIDBrand, appearance: GGIDAppearance = .system) -> GGIDTheme {
        GGIDTheme(id: id, displayName: displayName, palette: palette, typography: typography, metrics: metrics, brand: brand, appearance: appearance)
    }

    /// A theme from JSON - the same shape `JSONEncoder` produces for a
    /// `GGIDTheme`, so a design team can ship themes from a config file or
    /// a remote endpoint. Brand defaults to GGID when omitted.
    public static func decode(_ data: Data) throws -> GGIDTheme {
        let decoder = JSONDecoder()
        var theme = try decoder.decode(GGIDTheme.self, from: data)
        if theme.brand.name.isEmpty {
            theme.brand = GGIDBrand(name: "GGID", tagline: "", mark: .shield)
        }
        return theme
    }

    public func encoded() throws -> Data {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.prettyPrinted, .sortedKeys]
        return try encoder.encode(self)
    }
}
