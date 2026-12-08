import Foundation

/// Font weight, named so it survives Codable (a JSON theme says `"semibold"`).
public enum GGIDFontWeight: String, Sendable, Codable, CaseIterable {
    case regular, medium, semibold, bold, heavy, light
}

/// Type design of the system font used for a role.
public enum GGIDFontDesign: String, Sendable, Codable, CaseIterable {
    case `default`, rounded, serif, monospaced
}

/// One typographic role: size, weight, tracking and design.
public struct GGIDTextStyle: Sendable, Hashable, Codable {
    public var size: Double
    public var weight: GGIDFontWeight
    /// Extra letter spacing in points (negative tightens).
    public var tracking: Double
    public var design: GGIDFontDesign
    /// Uppercased text (for eyebrow labels).
    public var uppercase: Bool

    public init(size: Double, weight: GGIDFontWeight, tracking: Double = 0, design: GGIDFontDesign = .default, uppercase: Bool = false) {
        self.size = size
        self.weight = weight
        self.tracking = tracking
        self.design = design
        self.uppercase = uppercase
    }
}

/// The type scale of a theme. Sizes are points; the UI kit scales the two
/// display styles down on narrow layouts.
public struct GGIDTypography: Sendable, Hashable, Codable {
    /// Brand word-mark next to the mark.
    public var brand: GGIDTextStyle
    /// Small letter-spaced label above a title ("SECURE ACCESS").
    public var eyebrow: GGIDTextStyle
    /// Screen title inside a card.
    public var title: GGIDTextStyle
    /// Hero headline on wide layouts.
    public var display: GGIDTextStyle
    /// Card subtitle / helper text.
    public var body: GGIDTextStyle
    /// Captions, footnotes, legal text.
    public var caption: GGIDTextStyle
    /// Text field content and buttons.
    public var control: GGIDTextStyle

    public init(brand: GGIDTextStyle, eyebrow: GGIDTextStyle, title: GGIDTextStyle, display: GGIDTextStyle, body: GGIDTextStyle, caption: GGIDTextStyle, control: GGIDTextStyle) {
        self.brand = brand
        self.eyebrow = eyebrow
        self.title = title
        self.display = display
        self.body = body
        self.caption = caption
        self.control = control
    }

    /// San Francisco, default weights - the baseline the built-in themes tweak.
    public static let system = GGIDTypography(
        brand: GGIDTextStyle(size: 17, weight: .semibold, tracking: -0.2),
        eyebrow: GGIDTextStyle(size: 11, weight: .semibold, tracking: 1.6, uppercase: true),
        title: GGIDTextStyle(size: 28, weight: .bold, tracking: -0.6),
        display: GGIDTextStyle(size: 44, weight: .bold, tracking: -1.2),
        body: GGIDTextStyle(size: 15, weight: .regular),
        caption: GGIDTextStyle(size: 12, weight: .regular),
        control: GGIDTextStyle(size: 15, weight: .medium)
    )

    /// Editorial: serif display and titles, sans for everything else.
    public static let editorial = GGIDTypography(
        brand: GGIDTextStyle(size: 17, weight: .semibold, tracking: 0.2, design: .serif),
        eyebrow: GGIDTextStyle(size: 11, weight: .semibold, tracking: 1.8, uppercase: true),
        title: GGIDTextStyle(size: 30, weight: .semibold, tracking: -0.4, design: .serif),
        display: GGIDTextStyle(size: 50, weight: .semibold, tracking: -0.8, design: .serif),
        body: GGIDTextStyle(size: 15, weight: .regular),
        caption: GGIDTextStyle(size: 12, weight: .regular),
        control: GGIDTextStyle(size: 15, weight: .medium)
    )

    /// Soft and friendly: rounded design throughout.
    public static let rounded = GGIDTypography(
        brand: GGIDTextStyle(size: 17, weight: .bold, tracking: -0.2, design: .rounded),
        eyebrow: GGIDTextStyle(size: 11, weight: .bold, tracking: 1.4, design: .rounded, uppercase: true),
        title: GGIDTextStyle(size: 27, weight: .bold, tracking: -0.5, design: .rounded),
        display: GGIDTextStyle(size: 42, weight: .bold, tracking: -1.0, design: .rounded),
        body: GGIDTextStyle(size: 15, weight: .regular, design: .rounded),
        caption: GGIDTextStyle(size: 12, weight: .regular, design: .rounded),
        control: GGIDTextStyle(size: 15, weight: .semibold, design: .rounded)
    )
}

/// Sizes and shape decisions of a theme.
public struct GGIDMetrics: Sendable, Hashable, Codable {
    public enum FieldStyle: String, Sendable, Codable { case filled, outlined }
    public enum CardStyle: String, Sendable, Codable { case solid, glass }

    public var cardRadius: Double
    public var controlRadius: Double
    public var fieldHeight: Double
    public var buttonHeight: Double
    public var fieldStyle: FieldStyle
    public var cardStyle: CardStyle
    /// Maximum width of the form column.
    public var cardWidth: Double
    /// Width at which the UI switches from stacked to side-by-side layout.
    public var wideLayoutBreakpoint: Double
    /// Width of the hero pane on side-by-side layouts (before it stretches).
    public var heroMinWidth: Double
    /// Whether buttons get a horizontal gradient (accent -> accentSecondary).
    public var gradientButtons: Bool
    /// How strongly the mesh background animates (0 disables it).
    public var backgroundMotion: Double

    public init(cardRadius: Double = 22, controlRadius: Double = 12, fieldHeight: Double = 50, buttonHeight: Double = 50,
                fieldStyle: FieldStyle = .filled, cardStyle: CardStyle = .solid, cardWidth: Double = 440,
                wideLayoutBreakpoint: Double = 860, heroMinWidth: Double = 380, gradientButtons: Bool = true,
                backgroundMotion: Double = 1) {
        self.cardRadius = cardRadius
        self.controlRadius = controlRadius
        self.fieldHeight = fieldHeight
        self.buttonHeight = buttonHeight
        self.fieldStyle = fieldStyle
        self.cardStyle = cardStyle
        self.cardWidth = cardWidth
        self.wideLayoutBreakpoint = wideLayoutBreakpoint
        self.heroMinWidth = heroMinWidth
        self.gradientButtons = gradientButtons
        self.backgroundMotion = backgroundMotion
    }

    public static let standard = GGIDMetrics()
    public static let sharp = GGIDMetrics(cardRadius: 10, controlRadius: 8, fieldHeight: 46, buttonHeight: 46, fieldStyle: .outlined, gradientButtons: false)
    public static let soft = GGIDMetrics(cardRadius: 28, controlRadius: 16, fieldHeight: 54, buttonHeight: 54, cardStyle: .glass)
}

/// The product the screens belong to.
public struct GGIDBrand: Sendable, Hashable, Codable {
    /// The mark in the brand tile. Encoded as one string in theme JSON:
    /// `scales`, `shield`, `rings`, `monogram:VC` or `symbol:star.fill`.
    public enum Mark: Sendable, Hashable, Codable {
        /// Scales of justice drawn from SF Symbols.
        case scales
        /// Shield with a keyhole.
        case shield
        /// Two interlocking rings (federation).
        case rings
        /// Letters in a disc, e.g. "VC".
        case monogram(String)
        /// A custom SF Symbol name, rendered inside the mark disc.
        case symbol(String)

        public var rawValue: String {
            switch self {
            case .scales: "scales"
            case .shield: "shield"
            case .rings: "rings"
            case .monogram(let text): "monogram:\(text)"
            case .symbol(let name): "symbol:\(name)"
            }
        }

        public init?(rawValue: String) {
            switch rawValue {
            case "scales": self = .scales
            case "shield": self = .shield
            case "rings": self = .rings
            default:
                for prefix in ["monogram", "symbol"] where rawValue.hasPrefix("\(prefix):") {
                    self = prefix == "monogram"
                        ? .monogram(String(rawValue.dropFirst(prefix.count + 1)))
                        : .symbol(String(rawValue.dropFirst(prefix.count + 1)))
                    return
                }
                return nil
            }
        }

        public init(from decoder: Decoder) throws {
            let container = try decoder.singleValueContainer()
            let raw = try container.decode(String.self)
            guard let mark = Mark(rawValue: raw) else {
                throw DecodingError.dataCorruptedError(in: container, debugDescription: "unknown brand mark \"\(raw)\"")
            }
            self = mark
        }

        public func encode(to encoder: Encoder) throws {
            var container = encoder.singleValueContainer()
            try container.encode(rawValue)
        }

        public var monogramText: String? {
            if case .monogram(let text) = self { return text }
            return nil
        }

        public var symbolName: String? {
            switch self {
            case .scales: return "scalemass.fill"
            case .shield: return "lock.shield.fill"
            case .rings: return "circle.circle.fill"
            case .symbol(let name): return name
            case .monogram: return nil
            }
        }
    }

    public var name: String
    public var tagline: String
    public var mark: Mark

    public init(name: String, tagline: String, mark: Mark) {
        self.name = name
        self.tagline = tagline
        self.mark = mark
    }
}
