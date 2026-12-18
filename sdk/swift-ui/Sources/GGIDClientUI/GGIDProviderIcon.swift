import SwiftUI
import GGIDTheme
import GGIDClient

// Brand marks of the sign-in providers. They are drawn, not bundled, so the
// UI kit stays a source-only package; the shapes are simplified from the
// brands' own marks and sit on a white badge inside the themed tile.

/// A provider's mark at `size` points. Brand colors are fixed by the brands;
/// only the Apple and GitHub marks follow the appearance (they are mono).
public struct GGIDProviderIcon: View {
    let provider: GGIDSocialProvider
    var size: CGFloat = 18
    @Environment(\.ggidIsDark) private var isDark

    public init(_ provider: GGIDSocialProvider, size: CGFloat = 18) {
        self.provider = provider
        self.size = size
    }

    public var body: some View {
        switch provider {
        case .apple:
            Image(systemName: "apple.logo")
                .font(.system(size: size * 1.05, weight: .semibold))
                .symbolRenderingMode(.monochrome)
        case .google:
            GoogleGlyph().glyph(size)
        case .microsoft:
            MicrosoftGlyph().glyph(size)
        case .github:
            GitHubGlyph().glyph(size)
                .foregroundStyle(isDark ? Color.white : Color.black)
        case .gitlab:
            GitLabGlyph().glyph(size)
        case .enterprise:
            Image(systemName: "key.fill")
                .font(.system(size: size, weight: .semibold))
                .symbolRenderingMode(.hierarchical)
        }
    }
}

/// Passkeys are an app-provided option (the app runs `ASAuthorization`
/// itself); the UI kit only needs the mark for the button.
public struct GGIDPasskeyIcon: View {
    var size: CGFloat = 18

    public init(size: CGFloat = 18) {
        self.size = size
    }

    public var body: some View {
        Image(systemName: "person.badge.key.fill")
            .font(.system(size: size, weight: .semibold))
            .symbolRenderingMode(.hierarchical)
    }
}

// MARK: - Glyphs (drawn in a 24 x 24 box)

private extension View {
    /// Scales a glyph drawn in a 24 x 24 box to `size` points.
    func glyph(_ size: CGFloat) -> some View {
        frame(width: 24, height: 24)
            .scaleEffect(size / 24)
            .frame(width: size, height: size)
    }
}

private func brandColor(_ hex: UInt32) -> Color {
    Color(
        .sRGB,
        red: Double((hex >> 16) & 0xFF) / 255,
        green: Double((hex >> 8) & 0xFF) / 255,
        blue: Double(hex & 0xFF) / 255,
        opacity: 1
    )
}

/// The four-color "G": blue right + bar, green bottom, yellow left, red top.
struct GoogleGlyph: View {
    var body: some View {
        ZStack {
            arc(0x4285F4, from: 315, to: 390)
            arc(0x34A853, from: 30, to: 150)
            arc(0xFBBC05, from: 150, to: 210)
            arc(0xEA4335, from: 210, to: 315)
            // The horizontal bar of the G.
            Rectangle()
                .fill(brandColor(0x4285F4))
                .frame(width: 11.5, height: 4)
                .offset(x: 5.8, y: 0)
        }
    }

    private func arc(_ hex: UInt32, from: Double, to: Double) -> some View {
        Path { path in
            path.addArc(
                center: CGPoint(x: 12, y: 12), radius: 9.5,
                startAngle: .degrees(from), endAngle: .degrees(to), clockwise: false
            )
        }
        .stroke(brandColor(hex), style: StrokeStyle(lineWidth: 4, lineCap: .butt))
    }
}

/// The four-window flag: red, green, blue, yellow.
struct MicrosoftGlyph: View {
    var body: some View {
        let gap: CGFloat = 1.4
        let side: CGFloat = (24 - gap) / 2
        VStack(spacing: gap) {
            HStack(spacing: gap) {
                Rectangle().fill(brandColor(0xF25022))
                Rectangle().fill(brandColor(0x7FBA00))
            }
            HStack(spacing: gap) {
                Rectangle().fill(brandColor(0x00A4EF))
                Rectangle().fill(brandColor(0xFFB900))
            }
        }
        .frame(width: side * 2 + gap, height: side * 2 + gap)
    }
}

/// Octocat head: a round face with two pointed ears.
struct GitHubGlyph: View {
    var body: some View {
        Path { path in
            path.addEllipse(in: CGRect(x: 4.5, y: 7, width: 15, height: 14.5))
            path.move(to: CGPoint(x: 5.2, y: 9.2))
            path.addLine(to: CGPoint(x: 4.6, y: 2.6))
            path.addLine(to: CGPoint(x: 10.4, y: 5.8))
            path.closeSubpath()
            path.move(to: CGPoint(x: 18.8, y: 9.2))
            path.addLine(to: CGPoint(x: 19.4, y: 2.6))
            path.addLine(to: CGPoint(x: 13.6, y: 5.8))
            path.closeSubpath()
        }
        .fill(style: FillStyle(eoFill: false))
    }
}

/// Tanuki: two swept-back wings and a chin wedge, in GitLab's orange pair.
struct GitLabGlyph: View {
    var body: some View {
        ZStack {
            Path { path in
                path.move(to: CGPoint(x: 12, y: 21.6))
                path.addLine(to: CGPoint(x: 2.6, y: 14.6))
                path.addLine(to: CGPoint(x: 4.9, y: 7.4))
                path.addLine(to: CGPoint(x: 8.2, y: 14.6))
                path.closeSubpath()
                path.move(to: CGPoint(x: 12, y: 21.6))
                path.addLine(to: CGPoint(x: 21.4, y: 14.6))
                path.addLine(to: CGPoint(x: 19.1, y: 7.4))
                path.addLine(to: CGPoint(x: 15.8, y: 14.6))
                path.closeSubpath()
            }
            .fill(brandColor(0xE24329))
            Path { path in
                path.move(to: CGPoint(x: 8.2, y: 14.6))
                path.addLine(to: CGPoint(x: 15.8, y: 14.6))
                path.addLine(to: CGPoint(x: 12, y: 21.6))
                path.closeSubpath()
            }
            .fill(brandColor(0xFC6D26))
        }
    }
}
