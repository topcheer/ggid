import Foundation

/// A theme color as two sRGB hex values (light and dark appearance).
///
/// Stored as plain numbers so a theme can be encoded to JSON, sent over the
/// wire and compared for equality. SwiftUI / UIKit / AppKit colors are
/// created from it at render time (see `GGIDTheme+SwiftUI.swift`).
public struct GGIDColor: Sendable, Hashable, Codable {
    /// `0xRRGGBB` for the light appearance.
    public var light: UInt32
    /// `0xRRGGBB` for the dark appearance.
    public var dark: UInt32
    /// 0...1, applied to both appearances.
    public var opacity: Double

    public init(_ hex: UInt32, opacity: Double = 1) {
        self.light = hex
        self.dark = hex
        self.opacity = opacity
    }

    public init(light: UInt32, dark: UInt32, opacity: Double = 1) {
        self.light = light
        self.dark = dark
        self.opacity = opacity
    }

    /// Parses `RRGGBB`, `#RRGGBB`, `RRGGBBAA` or `#RRGGBBAA` (alpha `00`...`ff`).
    public init?(hex: String) {
        var text = hex.trimmingCharacters(in: .whitespacesAndNewlines)
        if text.hasPrefix("#") { text.removeFirst() }
        guard text.count == 6 || text.count == 8,
              let value = UInt32(text, radix: 16)
        else { return nil }
        if text.count == 8 {
            let alpha = Double(value & 0xFF) / 255
            self.init(value >> 8, opacity: alpha)
        } else {
            self.init(value)
        }
    }

    /// Same color in both appearances.
    public var isDynamic: Bool { light != dark }

    /// `"#RRGGBB"` of the light value (what a JSON theme file shows by default).
    public var hexString: String {
        String(format: "#%06X", light)
    }

    public static let clear = GGIDColor(0x000000, opacity: 0)
    public static let white = GGIDColor(0xFFFFFF)
    public static let black = GGIDColor(0x000000)

    // MARK: Codable

    /// A single string (`"#RRGGBB"`) is accepted for a non-dynamic color; an
    /// object `{ "light": "#...", "dark": "#...", "opacity": 0.5 }` for a
    /// dynamic one.
    public init(from decoder: Decoder) throws {
        if let single = try? decoder.singleValueContainer(),
           let text = try? single.decode(String.self),
           let parsed = GGIDColor(hex: text) {
            self = parsed
            return
        }
        let container = try decoder.container(keyedBy: CodingKeys.self)
        let lightText = try container.decode(String.self, forKey: .light)
        guard let light = GGIDColor(hex: lightText) else {
            throw DecodingError.dataCorruptedError(forKey: .light, in: container, debugDescription: "not #RRGGBB")
        }
        let darkText = try container.decodeIfPresent(String.self, forKey: .dark) ?? lightText
        guard let dark = GGIDColor(hex: darkText) else {
            throw DecodingError.dataCorruptedError(forKey: .dark, in: container, debugDescription: "not #RRGGBB")
        }
        let opacity = try container.decodeIfPresent(Double.self, forKey: .opacity) ?? 1
        self.init(light: light.light, dark: dark.light, opacity: opacity)
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(String(format: "#%06X", light), forKey: .light)
        if isDynamic {
            try container.encode(String(format: "#%06X", dark), forKey: .dark)
        }
        if opacity != 1 {
            try container.encode(opacity, forKey: .opacity)
        }
    }

    private enum CodingKeys: String, CodingKey {
        case light, dark, opacity
    }
}

/// Red, green, blue and alpha in 0...1 for the given appearance.
public struct GGIDColorComponents: Sendable, Equatable {
    public let red: Double
    public let green: Double
    public let blue: Double
    public let alpha: Double

    public init(red: Double, green: Double, blue: Double, alpha: Double) {
        self.red = red
        self.green = green
        self.blue = blue
        self.alpha = alpha
    }

    public init(_ color: GGIDColor, dark: Bool) {
        let hex = dark ? color.dark : color.light
        self.init(
            red: Double((hex >> 16) & 0xFF) / 255,
            green: Double((hex >> 8) & 0xFF) / 255,
            blue: Double(hex & 0xFF) / 255,
            alpha: color.opacity
        )
    }

    /// Relative luminance (WCAG) - lets a theme decide whether text on a
    /// tinted surface should be light or dark.
    public var luminance: Double {
        func channel(_ value: Double) -> Double {
            value <= 0.03928 ? value / 12.92 : pow((value + 0.055) / 1.055, 2.4)
        }
        return 0.2126 * channel(red) + 0.7152 * channel(green) + 0.0722 * channel(blue)
    }

    public var isLight: Bool { luminance > 0.5 }
}
