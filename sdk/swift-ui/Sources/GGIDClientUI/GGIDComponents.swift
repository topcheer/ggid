import SwiftUI
import GGIDTheme

// Building blocks shared by the auth screens. All of them read the theme
// from the environment, so they restyle automatically when it changes.

// MARK: - Text

extension Text {
    /// Applies a theme text style (size, weight, tracking, design, case).
    func ggidStyle(_ style: GGIDTextStyle) -> some View {
        font(Font(style))
            .tracking(style.tracking)
            .textCase(style.uppercase ? .uppercase : nil)
    }
}

extension View {
    /// Foreground color with a hierarchy role.
    func ggidForeground(_ role: GGIDTextColorRole) -> some View {
        modifier(GGIDForegroundModifier(role: role))
    }

    /// Numeric keypad hint; AppKit has no software keyboard.
    @ViewBuilder func ggidNumericKeyboard() -> some View {
        #if canImport(UIKit)
        keyboardType(.numberPad)
        #else
        self
        #endif
    }

    /// Email keyboard hint; AppKit has no software keyboard.
    @ViewBuilder func ggidEmailKeyboard() -> some View {
        #if canImport(UIKit)
        keyboardType(.emailAddress)
        #else
        self
        #endif
    }
}

// MARK: - Platform traits

/// How the kit adapts to the device it runs on.
enum GGIDPlatformTraits {
    /// Whether a form focuses its first field as soon as it appears. Yes on
    /// the Mac, where the keyboard is hardware. No on iPhone and iPad: the
    /// software keyboard would cover half the screen before the user has read
    /// the form, and scroll the brand lockup out of view.
    static let focusesFirstFieldOnAppear: Bool = {
        #if os(macOS)
        true
        #else
        false
        #endif
    }()
}

public enum GGIDTextColorRole: Sendable {
    case primary, secondary, tertiary, accent, onAccent, error, success
}

struct GGIDForegroundModifier: ViewModifier {
    let role: GGIDTextColorRole
    @Environment(\.ggidTheme) private var theme

    func body(content: Content) -> some View {
        let color: Color = switch role {
        case .primary: Color(theme.palette.textPrimary)
        case .secondary: Color(theme.palette.textSecondary)
        case .tertiary: Color(theme.palette.textTertiary)
        case .accent: Color(theme.palette.accent)
        case .onAccent: Color(theme.palette.onAccent)
        case .error: Color(theme.palette.error)
        case .success: Color(theme.palette.success)
        }
        return content.foregroundStyle(color)
    }
}

// MARK: - Buttons

public struct GGIDButton: View {
    public enum Variant: Sendable, Equatable { case primary, tonal, quiet, destructive }

    let title: String
    var systemImage: String?
    var isLoading: Bool
    var variant: Variant
    var fillsWidth: Bool
    let action: () -> Void

    @Environment(\.ggidTheme) private var theme

    public init(_ title: String, systemImage: String? = nil, isLoading: Bool = false, variant: Variant = .primary,
                fillsWidth: Bool = true, action: @escaping () -> Void) {
        self.title = title
        self.systemImage = systemImage
        self.isLoading = isLoading
        self.variant = variant
        self.fillsWidth = fillsWidth
        self.action = action
    }

    public var body: some View {
        Button(action: action) {
            HStack(spacing: 8) {
                if isLoading {
                    ProgressView()
                        .controlSize(.small)
                        .tint(variant == .primary ? Color(theme.palette.onAccent) : Color(theme.palette.accent))
                } else if let systemImage {
                    Image(systemName: systemImage)
                        .font(.system(size: 14, weight: .semibold))
                }
                Text(title)
                    .font(Font(theme.typography.control))
                    .lineLimit(1)
            }
            .padding(.horizontal, 18)
            .frame(maxWidth: fillsWidth ? .infinity : nil)
            .frame(height: theme.metrics.buttonHeight)
            .contentShape(Rectangle())
        }
        .buttonStyle(GGIDButtonStyle(variant: variant))
        .disabled(isLoading)
    }
}

struct GGIDButtonStyle: ButtonStyle {
    let variant: GGIDButton.Variant
    @Environment(\.ggidTheme) private var theme
    @Environment(\.ggidIsDark) private var isDark
    @State private var hovering = false

    func makeBody(configuration: Configuration) -> some View {
        let palette = theme.palette
        let radius = theme.metrics.controlRadius
        let fill: AnyView = switch variant {
        case .primary:
            if theme.metrics.gradientButtons {
                AnyView(LinearGradient(colors: [Color(palette.accent), Color(palette.accentSecondary)], startPoint: .topLeading, endPoint: .bottomTrailing))
            } else {
                AnyView(Color(palette.accent))
            }
        case .tonal: AnyView(Color(palette.accentSoft))
        case .quiet: AnyView(Color.clear)
        case .destructive: AnyView(Color(palette.errorSoft))
        }
        let foreground: Color = switch variant {
        case .primary: Color(palette.onAccent)
        case .tonal: Color(palette.accent)
        case .quiet: Color(palette.accent)
        case .destructive: Color(palette.error)
        }
        let border: Color = switch variant {
        case .primary: .clear
        case .tonal, .quiet: Color(palette.border).opacity(variant == .quiet ? 0 : 1)
        case .destructive: Color(palette.error).opacity(0.25)
        }

        return configuration.label
            .foregroundStyle(foreground)
            .background(fill)
            .clipShape(RoundedRectangle(cornerRadius: radius, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: radius, style: .continuous)
                    .stroke(border, lineWidth: 1)
            )
            .overlay(
                RoundedRectangle(cornerRadius: radius, style: .continuous)
                    .fill(Color(palette.hover).opacity(hovering && !configuration.isPressed ? 1 : 0))
            )
            .overlay(
                variant == .primary
                    ? RoundedRectangle(cornerRadius: radius, style: .continuous)
                        .stroke(
                            LinearGradient(colors: [.white.opacity(isDark ? 0.18 : 0.35), .clear], startPoint: .top, endPoint: .center),
                            lineWidth: 1
                        )
                        .padding(0.5)
                    : nil
            )
            .shadow(color: variant == .primary ? Color(palette.accent).opacity(isDark ? 0.35 : 0.28) : .clear, radius: 14, y: 6)
            .scaleEffect(configuration.isPressed ? 0.985 : 1)
            .opacity(configuration.isPressed ? 0.92 : 1)
            .animation(.snappy(duration: 0.18), value: configuration.isPressed)
            .animation(.easeOut(duration: 0.15), value: hovering)
            .onHover { hovering = $0 }
    }
}

// MARK: - Card

struct GGIDCard<Content: View>: View {
    @ViewBuilder let content: () -> Content
    @Environment(\.ggidTheme) private var theme
    @Environment(\.ggidIsDark) private var isDark

    var body: some View {
        let metrics = theme.metrics
        let palette = theme.palette
        content()
            .frame(maxWidth: metrics.cardWidth)
            .padding(28)
            .background {
                let shape = RoundedRectangle(cornerRadius: metrics.cardRadius, style: .continuous)
                switch metrics.cardStyle {
                case .solid:
                    shape.fill(Color(palette.surface))
                case .glass:
                    shape.fill(.ultraThinMaterial)
                    shape.fill(Color(palette.surface).opacity(isDark ? 0.62 : 0.55))
                }
            }
            .clipShape(RoundedRectangle(cornerRadius: metrics.cardRadius, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: metrics.cardRadius, style: .continuous)
                    .stroke(
                        LinearGradient(colors: [.white.opacity(isDark ? 0.12 : 0.7), Color(palette.border)], startPoint: .top, endPoint: .bottom),
                        lineWidth: 1
                    )
            )
            .shadow(color: .black.opacity(isDark ? 0.5 : 0.12), radius: 32, y: 18)
    }
}

// MARK: - Fields

/// A themed input container: leading icon, the field itself, optional
/// trailing accessory (e.g. a reveal toggle). Draws focus / error rings.
struct GGIDField<Content: View, Trailing: View>: View {
    let systemImage: String
    var invalid: Bool
    var focused: Bool
    @ViewBuilder let trailing: () -> Trailing
    @ViewBuilder let content: () -> Content

    @Environment(\.ggidTheme) private var theme

    init(systemImage: String, invalid: Bool = false, focused: Bool,
         @ViewBuilder trailing: @escaping () -> Trailing = { EmptyView() },
         @ViewBuilder content: @escaping () -> Content) {
        self.systemImage = systemImage
        self.invalid = invalid
        self.focused = focused
        self.trailing = trailing
        self.content = content
    }

    /// Inputs never autocapitalize or autocorrect; the autocapitalization
    /// modifier is UIKit-only.
    @ViewBuilder private var fieldContent: some View {
        #if canImport(UIKit)
        content()
            .textInputAutocapitalization(.never)
            .autocorrectionDisabled()
        #else
        content()
            .autocorrectionDisabled()
        #endif
    }

    var body: some View {
        let palette = theme.palette
        let metrics = theme.metrics
        let radius = metrics.controlRadius
        HStack(spacing: 12) {
            Image(systemName: systemImage)
                .font(.system(size: 16, weight: .medium))
                .symbolRenderingMode(.hierarchical)
                .foregroundStyle(focused ? Color(palette.accent) : Color(palette.textTertiary))
                .frame(width: 22)
                .contentTransition(.symbolEffect(.replace))
            fieldContent
                .font(Font(metrics.fieldStyle == .filled ? theme.typography.control : theme.typography.control))
                .foregroundStyle(Color(palette.textPrimary))
            trailing()
        }
        .padding(.horizontal, 16)
        .frame(height: metrics.fieldHeight)
        .background(
            metrics.fieldStyle == .filled
                ? AnyView(Color(palette.surfaceElevated))
                : AnyView(Color.clear)
        )
        .clipShape(RoundedRectangle(cornerRadius: radius, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: radius, style: .continuous)
                .stroke(
                    focused ? Color(palette.accent) : (invalid ? Color(palette.error) : Color(palette.border)),
                    lineWidth: focused ? 1.5 : 1
                )
        )
        .shadow(color: focused ? Color(palette.accent).opacity(0.16) : .clear, radius: 10, y: 2)
        .animation(.snappy(duration: 0.2), value: focused)
        .animation(.snappy(duration: 0.2), value: invalid)
    }
}

/// Label above a field, with the theme's caption style.
struct GGIDFieldLabel: View {
    let text: String
    @Environment(\.ggidTheme) private var theme

    var body: some View {
        Text(text)
            .font(Font(theme.typography.caption).weight(.semibold))
            .foregroundStyle(Color(theme.palette.textSecondary))
    }
}

// MARK: - Banner

struct GGIDBanner: View {
    let message: GGIDAuthMessage
    var dismiss: (() -> Void)?
    @Environment(\.ggidTheme) private var theme

    private var tint: Color {
        switch message.style {
        case .error: Color(theme.palette.error)
        case .info: Color(theme.palette.accent)
        case .success: Color(theme.palette.success)
        }
    }

    private var fill: Color {
        switch message.style {
        case .error: Color(theme.palette.errorSoft)
        case .info: Color(theme.palette.accentSoft)
        case .success: Color(theme.palette.successSoft)
        }
    }

    var body: some View {
        HStack(alignment: .top, spacing: 10) {
            Image(systemName: message.systemImage)
                .font(.system(size: 15, weight: .semibold))
                .foregroundStyle(tint)
                .padding(.top, 1.5)
            VStack(alignment: .leading, spacing: 2) {
                if !message.title.isEmpty {
                    Text(message.title)
                        .font(Font(theme.typography.control).weight(.semibold))
                        .foregroundStyle(Color(theme.palette.textPrimary))
                }
                Text(message.message)
                    .font(Font(theme.typography.caption))
                    .foregroundStyle(Color(theme.palette.textSecondary))
                    .fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 0)
            if let dismiss {
                Button(action: dismiss) {
                    Image(systemName: "xmark")
                        .font(.system(size: 11, weight: .bold))
                        .foregroundStyle(Color(theme.palette.textTertiary))
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Dismiss")
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 11)
        .background(
            RoundedRectangle(cornerRadius: theme.metrics.controlRadius, style: .continuous)
                .fill(fill)
        )
        .overlay(
            RoundedRectangle(cornerRadius: theme.metrics.controlRadius, style: .continuous)
                .stroke(tint.opacity(0.22), lineWidth: 1)
        )
        .accessibilityElement(children: .combine)
    }
}

// MARK: - Brand

/// The brand mark: a rounded tile with a gradient, an SF Symbol or a monogram.
struct GGIDBrandMark: View {
    var size: CGFloat = 44
    @Environment(\.ggidTheme) private var theme

    var body: some View {
        let palette = theme.palette
        ZStack {
            RoundedRectangle(cornerRadius: size * 0.3, style: .continuous)
                .fill(LinearGradient(colors: [Color(palette.accent), Color(palette.accentSecondary)], startPoint: .topLeading, endPoint: .bottomTrailing))
            RoundedRectangle(cornerRadius: size * 0.3, style: .continuous)
                .stroke(.white.opacity(0.22), lineWidth: 1)
                .padding(0.5)
            if let monogram = theme.brand.mark.monogramText {
                Text(monogram)
                    .font(.system(size: size * 0.4, weight: .bold, design: .rounded))
                    .foregroundStyle(Color(palette.onAccent))
            } else if let symbol = theme.brand.mark.symbolName {
                Image(systemName: symbol)
                    .font(.system(size: size * 0.46, weight: .semibold))
                    .foregroundStyle(Color(palette.onAccent))
                    .symbolRenderingMode(.hierarchical)
            }
        }
        .frame(width: size, height: size)
        .shadow(color: Color(palette.accent).opacity(0.35), radius: size * 0.35, y: size * 0.18)
    }
}

/// Brand row: mark + word-mark (+ optional tagline).
struct GGIDBrandLockup: View {
    var showsTagline = false
    @Environment(\.ggidTheme) private var theme

    var body: some View {
        HStack(spacing: 12) {
            GGIDBrandMark()
            VStack(alignment: .leading, spacing: 1) {
                Text(theme.brand.name).ggidStyle(theme.typography.brand)
                    .foregroundStyle(Color(theme.palette.textPrimary))
                if showsTagline, !theme.brand.tagline.isEmpty {
                    Text(theme.brand.tagline)
                        .font(Font(theme.typography.caption))
                        .foregroundStyle(Color(theme.palette.textTertiary))
                }
            }
        }
    }
}

// MARK: - Avatar + chips

struct GGIDAvatar: View {
    let name: String
    var size: CGFloat = 72
    @Environment(\.ggidTheme) private var theme

    private var initials: String {
        let parts = name.split(whereSeparator: { $0.isWhitespace || $0 == "@" || $0 == "." }).map(String.init)
        let letters = parts.prefix(2).compactMap { $0.first }.map(String.init)
        return letters.isEmpty ? "?" : letters.joined().uppercased()
    }

    var body: some View {
        let palette = theme.palette
        ZStack {
            Circle()
                .fill(LinearGradient(colors: [Color(palette.accent), Color(palette.accentSecondary)], startPoint: .topLeading, endPoint: .bottomTrailing))
            Circle().stroke(.white.opacity(0.25), lineWidth: 1).padding(0.5)
            Text(initials)
                .font(.system(size: size * 0.36, weight: .bold, design: .rounded))
                .foregroundStyle(Color(palette.onAccent))
        }
        .frame(width: size, height: size)
        .shadow(color: Color(palette.accent).opacity(0.3), radius: size * 0.3, y: size * 0.15)
    }
}

struct GGIDChip: View {
    let text: String
    var systemImage: String?
    var tint: GGIDTextColorRole = .accent
    @Environment(\.ggidTheme) private var theme

    private var color: Color {
        switch tint {
        case .success: Color(theme.palette.success)
        case .error: Color(theme.palette.error)
        default: Color(theme.palette.accent)
        }
    }

    var body: some View {
        HStack(spacing: 5) {
            if let systemImage {
                Image(systemName: systemImage).font(.system(size: 10, weight: .bold))
            }
            Text(text)
                .font(Font(theme.typography.caption).weight(.semibold))
                .lineLimit(1)
        }
        .foregroundStyle(color)
        .padding(.horizontal, 9)
        .padding(.vertical, 4)
        .background(Capsule().fill(color.opacity(0.13)))
    }
}

// MARK: - Background

/// Layered radial gradients over the page color - the "mesh" that gives the
/// screens depth. Animated slowly unless Reduce Motion is on.
struct GGIDMeshBackground: View {
    @Environment(\.ggidTheme) private var theme
    @Environment(\.ggidIsDark) private var isDark
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var animate = false

    var body: some View {
        let palette = theme.palette
        let dark = isDark
        let motion = reduceMotion ? 0 : theme.metrics.backgroundMotion
        // Only the base color takes part in layout: it fills whatever the parent
        // proposes. The glows live in its `background`, because a ZStack takes
        // the size of its largest child and these are up to 700 pt wide - on a
        // phone that made the whole flow 700 pt wide, so the card (capped at
        // its own maximum) hung off both edges of the screen.
        Color(palette.background)
            .background {
                ZStack {
                    LinearGradient(colors: [Color(palette.backgroundAlt).opacity(0.9), Color(palette.background).opacity(0)],
                                   startPoint: .top, endPoint: .bottom)
                    Circle()
                        .fill(Color(palette.accentSecondary, dark: dark))
                        .frame(width: 620, height: 620)
                        .blur(radius: 120)
                        .opacity(dark ? 0.28 : 0.22)
                        .offset(x: animate ? -140 : -60, y: animate ? -40 : -120)
                    Circle()
                        .fill(Color(palette.accent, dark: dark))
                        .frame(width: 560, height: 560)
                        .blur(radius: 130)
                        .opacity(dark ? 0.25 : 0.2)
                        .offset(x: animate ? 180 : 120, y: animate ? 160 : 80)
                    Circle()
                        .fill(Color(palette.backgroundAlt, dark: dark))
                        .frame(width: 700, height: 700)
                        .blur(radius: 140)
                        .opacity(0.5)
                        .offset(x: 60, y: animate ? 420 : 360)
                }
            }
            .clipped()
            .ignoresSafeArea()
            .onAppear {
                guard motion > 0 else { return }
                withAnimation(.easeInOut(duration: 16 / motion).repeatForever(autoreverses: true)) {
                    animate = true
                }
            }
    }
}

// MARK: - Theme picker

/// Menu listing themes (with a three-color swatch each) and the appearance.
/// Drop it into a settings toolbar to let users restyle the auth screens.
public struct GGIDThemePicker: View {
    @Bindable var controller: GGIDThemeController
    @Environment(\.ggidTheme) private var theme

    public init(_ controller: GGIDThemeController) {
        self.controller = controller
    }

    public var body: some View {
        Menu {
            ForEach(controller.themes) { candidate in
                Button {
                    controller.select(candidate.id)
                } label: {
                    if candidate.id == controller.selectedID {
                        Label(candidate.displayName, systemImage: "checkmark")
                    } else {
                        Text(candidate.displayName)
                    }
                }
            }
            Divider()
            ForEach(GGIDAppearance.allCases, id: \.rawValue) { appearance in
                Button {
                    controller.appearance = appearance
                } label: {
                    if controller.appearance == appearance {
                        Label(appearance.displayName, systemImage: "checkmark")
                    } else {
                        Text(appearance.displayName)
                    }
                }
            }
        } label: {
            HStack(spacing: 8) {
                Swatch(theme: controller.theme)
                Text(controller.theme.displayName)
                    .font(Font(theme.typography.control))
                Image(systemName: "chevron.up.chevron.down")
                    .font(.system(size: 10, weight: .bold))
                    .foregroundStyle(Color(theme.palette.textTertiary))
            }
            .foregroundStyle(Color(theme.palette.textPrimary))
            .padding(.horizontal, 12)
            .padding(.vertical, 7)
            .background(Capsule().fill(Color(theme.palette.surfaceElevated)))
            .overlay(Capsule().stroke(Color(theme.palette.border), lineWidth: 1))
        }
        .menuStyle(.borderlessButton)
        .fixedSize()
    }

    private struct Swatch: View {
        let theme: GGIDTheme
        var body: some View {
            HStack(spacing: -4) {
                Circle().fill(Color(theme.palette.accent)).frame(width: 14, height: 14)
                Circle().fill(Color(theme.palette.accentSecondary)).frame(width: 14, height: 14)
                Circle().fill(Color(theme.palette.background, dark: true)).frame(width: 14, height: 14)
            }
            .overlay(Circle().stroke(.white.opacity(0.3), lineWidth: 0.5).frame(width: 14, height: 14).offset(x: 8))
        }
    }
}
