import SwiftUI
import GGIDTheme
#if canImport(UIKit)
import UIKit
#elseif canImport(AppKit)
import AppKit
#endif

// SwiftUI bridges for the plain-value theme types in GGIDTheme.

public extension Color {
    /// A dynamic color that follows the light / dark values of `ggid`.
    init(_ ggid: GGIDColor) {
        #if canImport(UIKit)
        self.init(uiColor: UIColor { traits in
            Self.uiColor(ggid, dark: traits.userInterfaceStyle == .dark)
        })
        #elseif canImport(AppKit)
        self.init(nsColor: NSColor(name: nil, dynamicProvider: { appearance in
            let dark = appearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua
            let c = GGIDColorComponents(ggid, dark: dark)
            return NSColor(colorSpace: .sRGB, components: [c.red, c.green, c.blue, c.alpha], count: 4)
        }))
        #else
        self.init(.sRGB, components: Self.components(ggid, dark: false))
        #endif
    }

    /// The light or dark value explicitly - for drawing into images or when
    /// a view must not follow the system appearance (e.g. inside a hero pane
    /// that is always dark).
    init(_ ggid: GGIDColor, dark: Bool) {
        let components = GGIDColorComponents(ggid, dark: dark)
        self.init(.sRGB, red: components.red, green: components.green, blue: components.blue, opacity: components.alpha)
    }

    private static func components(_ ggid: GGIDColor, dark: Bool) -> (Double, Double, Double, Double) {
        let c = GGIDColorComponents(ggid, dark: dark)
        return (c.red, c.green, c.blue, c.alpha)
    }

    #if canImport(UIKit)
    private static func uiColor(_ ggid: GGIDColor, dark: Bool) -> UIColor {
        let c = GGIDColorComponents(ggid, dark: dark)
        return UIColor(red: c.red, green: c.green, blue: c.blue, alpha: c.alpha)
    }
    #endif
}

public extension Font {
    init(_ style: GGIDTextStyle) {
        self = Font.system(size: style.size, weight: style.weight.swiftUI, design: style.design.swiftUI)
    }
}

extension GGIDFontWeight {
    var swiftUI: Font.Weight {
        switch self {
        case .light: .light
        case .regular: .regular
        case .medium: .medium
        case .semibold: .semibold
        case .bold: .bold
        case .heavy: .heavy
        }
    }
}

extension GGIDFontDesign {
    var swiftUI: Font.Design {
        switch self {
        case .default: .default
        case .rounded: .rounded
        case .serif: .serif
        case .monospaced: .monospaced
        }
    }
}

// MARK: - Environment

extension EnvironmentValues {
    /// Active theme. Set with `.ggidTheme(_:)`; defaults to Courtroom.
    @Entry var ggidTheme: GGIDTheme = .virtualCourt
    /// Whether the environment is currently rendered in dark appearance
    /// (set by `.ggidTheme`, which owns the color scheme).
    @Entry var ggidIsDark: Bool = false
}

public extension View {
    /// Applies a theme: colors, fonts, metrics and the theme's appearance.
    func ggidTheme(_ theme: GGIDTheme) -> some View {
        modifier(GGIDThemeModifier(theme: theme))
    }
}

struct GGIDThemeModifier: ViewModifier {
    let theme: GGIDTheme

    func body(content: Content) -> some View {
        content
            .environment(\.ggidTheme, theme)
            .preferredColorScheme(theme.appearance.colorScheme)
    }
}

public extension GGIDAppearance {
    var colorScheme: ColorScheme? {
        switch self {
        case .system: nil
        case .light: .light
        case .dark: .dark
        }
    }
}

/// Tracks the active appearance so views can ask "am I dark right now?"
/// (dynamic colors adapt by themselves, but gradients and shadows often
/// need the explicit answer).
struct GGIDAppearanceReader: ViewModifier {
    @Environment(\.colorScheme) private var colorScheme

    func body(content: Content) -> some View {
        content.environment(\.ggidIsDark, colorScheme == .dark)
    }
}

public extension View {
    /// Tracks the active appearance for views that need to know whether they
    /// render dark right now (gradients, shadows). Apply once at the root,
    /// next to `.ggidTheme(_:)`.
    func ggidReadsAppearance() -> some View {
        modifier(GGIDAppearanceReader())
    }
}

// MARK: - Theme controller (runtime switching + persistence)

/// Holds the active theme, the list of selectable themes and the user's
/// appearance choice; persists the selection in `UserDefaults` so the app
/// restores it on launch.
@MainActor
@Observable
public final class GGIDThemeController {
    public private(set) var themes: [GGIDTheme]
    public var selectedID: String {
        didSet { persist() }
    }
    public var appearance: GGIDAppearance {
        didSet { persist() }
    }
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let key: String
    @ObservationIgnored private let appearanceKey: String

    /// - Parameters:
    ///   - themes: selectable themes; `selectedID` must be one of them or
    ///     the first is used.
    ///   - brand: applied to every theme so all of them carry your product.
    ///   - persistenceKey: UserDefaults key; pass nil to disable persistence.
    public init(themes: [GGIDTheme] = GGIDTheme.builtIn, brand: GGIDBrand? = nil,
                defaults: UserDefaults = .standard, persistenceKey: String? = "ggid.theme") {
        var list = themes
        if let brand {
            list = list.map { $0.with(brand: brand) }
        }
        self.themes = list
        self.defaults = defaults
        self.key = (persistenceKey ?? "ggid.theme") + ".id"
        self.appearanceKey = (persistenceKey ?? "ggid.theme") + ".appearance"
        let saved = persistenceKey == nil ? nil : defaults.string(forKey: key)
        self.selectedID = list.contains { $0.id == saved } ? saved! : list[0].id
        if let raw = persistenceKey == nil ? nil : defaults.string(forKey: appearanceKey),
           let savedAppearance = GGIDAppearance(rawValue: raw) {
            self.appearance = savedAppearance
        } else {
            self.appearance = .system
        }
    }

    /// The active theme with the user's appearance applied.
    public var theme: GGIDTheme {
        (themes.first { $0.id == selectedID } ?? themes[0]).with(appearance: appearance)
    }

    /// Adds (or replaces, by id) a theme and selects it.
    public func install(_ theme: GGIDTheme, select: Bool = true) {
        if let index = themes.firstIndex(where: { $0.id == theme.id }) {
            themes[index] = theme
        } else {
            themes.append(theme)
        }
        if select { selectedID = theme.id }
    }

    /// Loads a theme from JSON (config file / remote config) and installs it.
    @discardableResult
    public func install(jsonData: Data, select: Bool = true) throws -> GGIDTheme {
        let theme = try GGIDTheme.decode(jsonData)
        install(theme, select: select)
        return theme
    }

    public func select(_ id: String) {
        selectedID = id
    }

    private func persist() {
        defaults.set(selectedID, forKey: key)
        defaults.set(appearance.rawValue, forKey: appearanceKey)
    }
}
