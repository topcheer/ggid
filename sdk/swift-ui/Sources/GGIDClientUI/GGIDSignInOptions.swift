import SwiftUI
import GGIDTheme
import GGIDClient

// "Continue with ..." options under the credential form. Rendered on demand:
// the tenant's connectors (``GGIDClient/socialConnectors()``), filtered per
// platform, plus a passkey button when the app supports passkeys. Nothing is
// shown when the tenant offers none.

/// One tile of the sign-in options row.
public enum GGIDSignInOption: Sendable, Hashable, Identifiable {
    case social(GGIDSocialConnector)
    case passkey

    public var id: String {
        switch self {
        case .social(let connector): connector.provider
        case .passkey: "passkey"
        }
    }

    /// Provider family; `nil` for the passkey.
    public var provider: GGIDSocialProvider? {
        switch self {
        case .social(let connector): connector.kind
        case .passkey: nil
        }
    }

    public var connector: GGIDSocialConnector? {
        if case .social(let connector) = self { connector }
        else { nil }
    }
}

/// Loads the tenant's connectors and keeps the list the sign-in screen shows.
///
/// Deliberately quiet: when connectors cannot be loaded (offline, a tenant
/// without any) the row simply does not appear, so a network problem never
/// blocks the username / password form.
@MainActor
@Observable
public final class GGIDSignInOptionsModel {
    /// Connectors the tenant enables, filtered for this platform.
    public private(set) var connectors: [GGIDSocialConnector] = []
    /// Set once a load finished (or was not needed).
    public private(set) var isLoaded = false
    /// Why the last load failed, for diagnostics; never shown to the user.
    public private(set) var loadError: GGIDError?
    /// Whether the app offers a passkey button. The app runs the
    /// `ASAuthorization` request itself (`onPasskey`).
    public var passkeyEnabled: Bool

    /// Platform filter, injectable for tests. Apple connectors only show on
    /// Apple platforms; everything else shows everywhere.
    public var appleAvailable: Bool = GGIDSocialProvider.isApplePlatform

    public init(passkeyEnabled: Bool = false) {
        self.passkeyEnabled = passkeyEnabled
    }

    /// The buttons to render, in display order: passkey first (fastest),
    /// then connectors as the tenant lists them.
    public var options: [GGIDSignInOption] {
        var list: [GGIDSignInOption] = []
        if passkeyEnabled { list.append(.passkey) }
        list.append(contentsOf: connectors.filter { appleAvailable || $0.kind != .apple }.map { .social($0) })
        return list
    }

    /// Reads the connectors once per client (cached per issuer + tenant for
    /// ten minutes so re-created screens do not refetch). A no-op when the
    /// client has no ``GGIDConfig/socialRedirectURI``: the app opted out of
    /// social sign-in, so nothing is rendered.
    public func load(from client: GGIDClient) async {
        guard client.config.socialRedirectScheme != nil else {
            isLoaded = true
            return
        }
        let key = "\(client.config.issuer.absoluteString)|\(client.config.tenantID)"
        if let cached = Self.cache[key], Date().timeIntervalSince(cached.loadedAt) < Self.cacheTTL {
            connectors = cached.connectors
            isLoaded = true
            return
        }
        do {
            let loaded = try await client.socialConnectors()
            connectors = loaded
            Self.cache[key] = (loaded, Date())
            loadError = nil
        } catch let error as GGIDError {
            loadError = error
            connectors = []
        } catch {
            loadError = .network(underlying: error)
            connectors = []
        }
        isLoaded = true
    }

    /// Replaces the connector list (apps that already have it, or previews).
    public func replace(connectors: [GGIDSocialConnector]) {
        self.connectors = connectors
        isLoaded = true
    }

    /// Drops the cached connector lists so the next `load` refetches.
    public static func clearCache() {
        cache.removeAll()
    }

    private static let cacheTTL: TimeInterval = 600
    private static var cache: [String: (connectors: [GGIDSocialConnector], loadedAt: Date)] = [:]
}

/// Divider with a centered label ("or continue with").
struct GGIDOrDivider: View {
    let label: String
    @Environment(\.ggidTheme) private var theme

    var body: some View {
        HStack(spacing: 12) {
            Rectangle().fill(Color(theme.palette.border)).frame(height: 1)
            Text(label)
                .font(Font(theme.typography.caption))
                .foregroundStyle(Color(theme.palette.textTertiary))
                .fixedSize()
            Rectangle().fill(Color(theme.palette.border)).frame(height: 1)
        }
        .accessibilityElement(children: .combine)
    }
}

/// The sign-in options: divider + a tidy grid of equal tiles. Tiles keep
/// their brand colors; the Apple tile is black (white in dark appearance)
/// as Apple's guidelines require for its button.
public struct GGIDSignInOptions: View {
    let options: [GGIDSignInOption]
    var inProgressID: String?
    let strings: GGIDAuthStrings
    let action: (GGIDSignInOption) -> Void

    @Environment(\.ggidTheme) private var theme

    /// - Parameters:
    ///   - options: buttons to show; `nil` renders nothing.
    ///   - inProgressID: id of the option whose provider page is open.
    ///   - action: called with the chosen option. For `.social` call
    ///     ``GGIDClient/signIn(with:session:)``; for `.passkey` run the app's
    ///     own `ASAuthorization` request.
    public init(
        options: [GGIDSignInOption],
        inProgressID: String? = nil,
        strings: GGIDAuthStrings = .english,
        action: @escaping (GGIDSignInOption) -> Void
    ) {
        self.options = options
        self.inProgressID = inProgressID
        self.strings = strings
        self.action = action
    }

    public var body: some View {
        if options.isEmpty {
            EmptyView()
        } else {
            VStack(spacing: 14) {
                GGIDOrDivider(label: strings.orContinueWith)
                if options.count == 1 {
                    tile(options[0])
                } else {
                    // Arranged by GGIDTileGrid from the width it is proposed,
                    // during layout: the first frame is already the final one.
                    GGIDTileGrid(spacing: Self.spacing) {
                        ForEach(options) { option in
                            tile(option)
                        }
                    }
                }
            }
        }
    }

    // MARK: - Arrangement

    /// Width of a tile when every tile fits on one row.
    public nonisolated static let rowTileWidth: CGFloat = 168
    /// Narrowest grid column that still reads: the mark plus a two-line label.
    public nonisolated static let columnMinimum: CGFloat = 160
    /// Gap between tiles, rows and columns.
    public nonisolated static let spacing: CGFloat = 10

    /// How the tiles are arranged.
    public nonisolated enum Arrangement: Equatable {
        /// Every tile on one row, `rowTileWidth` wide each.
        case row
        /// A grid of that many equal columns; a long label wraps to two lines.
        case grid(columns: Int)
        /// One full-width tile per row (phones: no grid fits there).
        case stack
    }

    /// The arrangement for a row `availableWidth` points wide.
    public nonisolated static func arrangement(for count: Int, availableWidth: CGFloat) -> Arrangement {
        guard count > 1 else { return .row }
        if CGFloat(count) * rowTileWidth + CGFloat(count - 1) * spacing <= availableWidth {
            return .row
        }
        if count >= 3, 3 * columnMinimum + 2 * spacing <= availableWidth {
            return .grid(columns: 3)
        }
        if 2 * columnMinimum + spacing <= availableWidth {
            return .grid(columns: 2)
        }
        return .stack
    }

    private func tile(_ option: GGIDSignInOption) -> some View {
        let provider = option.provider
        let emphasized = provider == .apple
        return Button {
            action(option)
        } label: {
            HStack(spacing: 10) {
                ZStack {
                    if emphasized {
                        EmptyView()
                    } else {
                        Circle()
                            .fill(Color.white)
                            .frame(width: 28, height: 28)
                            .shadow(color: .black.opacity(0.08), radius: 2, y: 1)
                    }
                    switch option {
                    case .passkey:
                        GGIDPasskeyIcon(size: 17)
                            .foregroundStyle(Color(theme.palette.accent))
                    case .social(let connector):
                        GGIDProviderIcon(connector.kind, size: 17)
                            .foregroundStyle(emphasized ? Color.primary : Color.black)
                    }
                }
                Text(title(option))
                    .font(Font(theme.typography.control).weight(.semibold))
                    .lineLimit(2)
                    .minimumScaleFactor(0.85)
                    .multilineTextAlignment(.leading)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 7)
            .frame(maxWidth: .infinity)
            .frame(minHeight: 48)
            .contentShape(Rectangle())
        }
        .buttonStyle(GGIDSignInOptionButtonStyle(emphasized: emphasized))
        .disabled(inProgressID != nil)
        .overlay(alignment: .trailing) {
            if inProgressID == option.id {
                ProgressView()
                    .controlSize(.small)
                    .padding(.trailing, 12)
            }
        }
        .accessibilityLabel(title(option))
        .accessibilityIdentifier("ggid.signin.option.\(option.id)")
    }

    private func title(_ option: GGIDSignInOption) -> String {
        switch option {
        case .passkey: strings.passkeyButton
        case .social(let connector): strings.signInOptionTitle(provider: connector.kind, connectorName: connector.displayName)
        }
    }
}

struct GGIDSignInOptionButtonStyle: ButtonStyle {
    let emphasized: Bool
    @Environment(\.ggidTheme) private var theme
    @Environment(\.ggidIsDark) private var isDark
    @State private var hovering = false

    func makeBody(configuration: Configuration) -> some View {
        let palette = theme.palette
        let radius = theme.metrics.controlRadius
        let fill: Color = emphasized ? (isDark ? .white : .black) : Color(palette.surfaceElevated)
        let border: Color = emphasized ? .clear : Color(palette.border)
        return configuration.label
            .foregroundStyle(emphasized ? (isDark ? .black : .white) : Color(palette.textPrimary))
            .background(RoundedRectangle(cornerRadius: radius, style: .continuous).fill(fill))
            .overlay(
                RoundedRectangle(cornerRadius: radius, style: .continuous)
                    .stroke(border, lineWidth: 1)
            )
            .overlay(
                RoundedRectangle(cornerRadius: radius, style: .continuous)
                    .fill(Color(palette.hover).opacity(hovering && !configuration.isPressed ? 1 : 0))
            )
            .overlay(
                RoundedRectangle(cornerRadius: radius, style: .continuous)
                    .stroke(
                        LinearGradient(colors: [.white.opacity(isDark ? 0.16 : 0.5), .clear], startPoint: .top, endPoint: .center),
                        lineWidth: 1
                    )
                    .padding(0.5)
            )
            .shadow(color: emphasized ? Color.black.opacity(isDark ? 0 : 0.18) : Color.black.opacity(isDark ? 0.35 : 0.08), radius: 10, y: 4)
            .scaleEffect(configuration.isPressed ? 0.985 : 1)
            .opacity(configuration.isPressed ? 0.92 : 1)
            .animation(.snappy(duration: 0.18), value: configuration.isPressed)
            .animation(.easeOut(duration: 0.15), value: hovering)
            .onHover { hovering = $0 }
    }
}

/// picks is not predictable enough to lay a screen out on.
struct GGIDTileGrid: Layout {
    let spacing: CGFloat

    private struct Plan {
        var rows: [[(index: Int, size: CGSize)]]
        var tileWidth: CGFloat
        var size: CGSize
    }

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        // An unspecified width (an ideal-size query) means everything on one row.
        plan(for: proposal.width ?? .greatestFiniteMagnitude, subviews: subviews).size
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        let plan = plan(for: bounds.width, subviews: subviews)
        var y = bounds.minY
        for row in plan.rows {
            let rowHeight = row.map { $0.size.height }.max() ?? 0
            for (column, tile) in row.enumerated() {
                subviews[tile.index].place(
                    at: CGPoint(
                        x: bounds.minX + CGFloat(column) * (plan.tileWidth + spacing),
                        y: y + (rowHeight - tile.size.height) / 2
                    ),
                    anchor: .topLeading,
                    proposal: ProposedViewSize(width: plan.tileWidth, height: tile.size.height)
                )
            }
            y += rowHeight + spacing
        }
    }

    private func plan(for width: CGFloat, subviews: Subviews) -> Plan {
        let count = subviews.count
        let columns: Int
        let tileWidth: CGFloat
        switch GGIDSignInOptions.arrangement(for: count, availableWidth: width) {
        case .row:
            columns = max(count, 1)
            tileWidth = GGIDSignInOptions.rowTileWidth
        case .grid(let n):
            columns = n
            tileWidth = ((width - spacing * CGFloat(n - 1)) / CGFloat(n)).rounded(.down)
        case .stack:
            columns = 1
            tileWidth = width.rounded(.down)
        }
        // Whole-point tiles: the row is never a fraction wider than its proposal.
        var rows: [[(index: Int, size: CGSize)]] = []
        for start in stride(from: 0, to: count, by: columns) {
            let end = min(start + columns, count)
            var row: [(index: Int, size: CGSize)] = []
            for index in start..<end {
                row.append((index, subviews[index].sizeThatFits(ProposedViewSize(width: tileWidth, height: nil))))
            }
            rows.append(row)
        }
        let height = rows.map { $0.map { $0.size.height }.max() ?? 0 }.reduce(0, +) + spacing * CGFloat(max(rows.count - 1, 0))
        let totalWidth = tileWidth * CGFloat(columns) + spacing * CGFloat(max(columns - 1, 0))
        return Plan(rows: rows, tileWidth: tileWidth, size: CGSize(width: totalWidth, height: height))
    }
}
