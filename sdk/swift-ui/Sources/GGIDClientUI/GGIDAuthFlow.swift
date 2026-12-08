import SwiftUI
import GGIDTheme
import GGIDClient

// The ready-made auth screens: sign-in (credentials + sign-in options),
// MFA, consent, sign-up, password-change notice and profile. A
// ``GGIDAuthController`` holds the state and talks to ``GGIDClient``; the
// views only lay it out and restyle from the theme in the environment.

/// Sizes the auth flow promises to hold.
enum GGIDAuthLayout {
    /// Breathing room above and below the side-by-side layout. It is small so
    /// that the card also fits a 1024 x 768 window, the smallest the kit is laid
    /// out for: 687 pt of card under a 52 pt title bar leave 716 pt there.
    static let wideVerticalPadding: CGFloat = 12
    /// Height the flow gets in a 1024 x 768 window once its 52 pt title bar is
    /// taken off - the smallest window the side-by-side card must fit.
    static let smallestMacWindowContentHeight: CGFloat = 716
}

private extension View {
    /// A page shorter than the viewport is centred instead of pinned to the
    /// top (a tall iPad or a tall Mac window); a taller page scrolls as before.
    func fillingViewport(height: CGFloat) -> some View {
        frame(minHeight: max(0, height))
    }
}

/// State and actions behind ``GGIDAuthFlowView``.
@MainActor
@Observable
public final class GGIDAuthController {
    /// What the card shows.
    public enum Screen: Equatable {
        case signIn
        case mfa(GGIDClient.MFAChallenge)
        case signUp
        case consent(GGIDClient.ConsentRequest)
        /// The server wants the password changed before issuing tokens.
        case passwordChangeRequired(userID: String)
        case signedIn
    }

    public let client: GGIDClient
    public let options: GGIDSignInOptionsModel
    /// Wording of every label; also used to phrase errors.
    public var strings: GGIDAuthStrings

    public private(set) var screen: Screen
    public var username = ""
    public var password = ""
    public var email = ""
    public var signUpPassword = ""
    public var mfaCode = ""
    public var useBackupCode = false
    /// A credential / consent / sign-up request is running.
    public private(set) var busy = false
    /// The provider whose sign-in page is open (``GGIDSignInOption/id``).
    public private(set) var optionInProgress: String?
    /// Banner at the top of the card; `nil` hides it.
    public var message: GGIDAuthMessage?
    public private(set) var profile: UserProfile?
    public private(set) var profileUnavailable = false
    /// Apps that offer passkeys set this: it runs their `ASAuthorization`
    /// request and, on success, stores the session the app obtained.
    public var onPasskey: (() async -> Void)?
    /// Browser sheet used for social sign-in. `nil` means the SDK's
    /// (`ASWebAuthenticationSession`); demos and tests inject their own.
    public var webAuthenticationSession: (any GGIDWebAuthenticationSession)?
    /// Called with the new session after every successful sign-in.
    public var onSignedIn: ((Session) -> Void)?
    /// Called after the stored session was dropped (even if revocation was
    /// offline and the tokens may outlive it).
    public var onSignedOut: (() -> Void)?

    public init(client: GGIDClient, options: GGIDSignInOptionsModel = GGIDSignInOptionsModel(), strings: GGIDAuthStrings = .english) {
        self.client = client
        self.options = options
        self.strings = strings
        self.screen = client.currentSession() == nil ? .signIn : .signedIn
    }

    public var isSignedIn: Bool {
        client.currentSession() != nil
    }

    /// Password sign-in can start.
    public var canSubmit: Bool {
        !busy && optionInProgress == nil && !username.isEmpty && !password.isEmpty
    }

    public var canCreateAccount: Bool {
        !busy && !username.isEmpty && !email.isEmpty && !signUpPassword.isEmpty
    }

    public var canVerifyMFA: Bool {
        !busy && !mfaCode.isEmpty
    }

    /// Loads the sign-in options and, when a session exists, the profile.
    /// Call once when the flow view appears.
    public func appear() async {
        await options.load(from: client)
        if isSignedIn {
            screen = .signedIn
            await loadProfile()
        }
    }

    // MARK: - Credential sign-in

    public func signIn() async {
        guard canSubmit else { return }
        message = nil
        await withBusy {
            do {
                try await handle(client.signIn(username: username, password: password))
            } catch {
                fail(error)
            }
        }
    }

    public func verifyMFA() async {
        guard case .mfa(let challenge) = screen, canVerifyMFA else { return }
        message = nil
        await withBusy {
            do {
                try await handle(client.verifyMFA(challenge, code: mfaCode.trimmingCharacters(in: .whitespacesAndNewlines)))
            } catch {
                fail(error)
            }
        }
    }

    // MARK: - Consent

    public func approveConsent() async {
        guard case .consent(let consent) = screen else { return }
        message = nil
        await withBusy {
            do {
                let session = try await client.approveConsent(consent)
                await handleSignedIn(session)
            } catch {
                fail(error)
            }
        }
    }

    /// Declines the consent and returns to the form. Nothing is sent to the
    /// server: the pending ticket simply expires on its own.
    public func denyConsent() {
        guard case .consent = screen else { return }
        password = ""
        screen = .signIn
    }

    // MARK: - Sign-in options

    /// A connector tile was tapped. Passkey tiles are handed to the app
    /// (`onPasskey`); connectors run the browser flow of the SDK.
    public func signIn(with option: GGIDSignInOption) async {
        guard optionInProgress == nil, !busy else { return }
        message = nil
        switch option {
        case .passkey:
            guard let onPasskey else {
                message = GGIDAuthMessage(title: strings.passkeyButton, message: strings.passkeyUnavailable, style: .info)
                return
            }
            optionInProgress = option.id
            await onPasskey()
            optionInProgress = nil
            if isSignedIn { await handleSignedIn(client.currentSession()!) }
        case .social(let connector):
            optionInProgress = option.id
            defer { optionInProgress = nil }
            do {
                let session: Session
                if let webAuthenticationSession {
                    session = try await client.signIn(with: connector, session: webAuthenticationSession)
                } else {
                    session = try await client.signIn(with: connector)
                }
                await handleSignedIn(session)
            } catch {
                fail(error)
            }
        }
    }

    // MARK: - Sign-up

    public func showSignUp() {
        message = nil
        screen = .signUp
    }

    public func backToSignIn() {
        message = nil
        screen = .signIn
    }

    public func signUp() async {
        guard canCreateAccount else { return }
        message = nil
        await withBusy {
            do {
                _ = try await client.signUp(username: username, email: email, password: signUpPassword)
                password = ""
                signUpPassword = ""
                screen = .signIn
                message = GGIDAuthMessage(title: strings.signUpTitle, message: strings.accountCreated, style: .success)
            } catch {
                fail(error)
            }
        }
    }

    // MARK: - Session

    public func signOut() async {
        _ = await client.signOut()
        profile = nil
        screen = .signIn
        password = ""
        message = GGIDAuthMessage(title: strings.signedInTitle, message: strings.signedOutNotice, style: .info)
        onSignedOut?()
    }

    public func loadProfile() async {
        do {
            profile = try await client.userProfile()
            profileUnavailable = false
        } catch {
            if let error = error as? GGIDError, case .sessionExpired = error {
                profile = nil
                screen = .signIn
                message = strings.message(for: error)
            } else {
                profileUnavailable = true
            }
        }
    }

    // MARK: - Internals

    private func handle(_ result: GGIDClient.SignInResult) async {
        switch result {
        case .signedIn(let session):
            await handleSignedIn(session)
        case .mfaRequired(let challenge):
            mfaCode = ""
            screen = .mfa(challenge)
        case .consentRequired(let consent):
            screen = .consent(consent)
        case .passwordChangeRequired(let userID):
            screen = .passwordChangeRequired(userID: userID)
        }
    }

    private func handleSignedIn(_ session: Session) async {
        password = ""
        onSignedIn?(session)
        await loadProfile()
        screen = .signedIn
    }

    private func fail(_ error: any Error) {
        if let error = error as? GGIDError {
            if case .sessionExpired = error, case .signedIn = screen {
                screen = .signIn
            }
            message = strings.message(for: error)
        } else {
            message = GGIDAuthMessage(title: strings.errorTitle, message: strings.genericError, style: .error)
        }
    }

    private func withBusy(_ work: () async -> Void) async {
        busy = true
        defer { busy = false }
        await work()
    }
}

/// Layout of the card: title, subtitle, content, footer - shared by every
/// screen so spacing is identical across them.
struct GGIDCardLayout<Content: View>: View {
    let title: String
    let subtitle: String
    @ViewBuilder let content: () -> Content

    @Environment(\.ggidTheme) private var theme

    var body: some View {
        let palette = theme.palette
        VStack(alignment: .leading, spacing: 22) {
            VStack(alignment: .leading, spacing: 6) {
                Text(title)
                    .font(Font(theme.typography.title))
                    .foregroundStyle(Color(palette.textPrimary))
                    .fixedSize(horizontal: false, vertical: true)
                Text(subtitle)
                    .font(Font(theme.typography.body))
                    .foregroundStyle(Color(palette.textSecondary))
                    .fixedSize(horizontal: false, vertical: true)
            }
            content()
        }
    }
}

/// The complete auth flow: hero pane + card on wide windows, card alone on
/// compact ones. Theme it with `.ggidTheme(_:)`; drop a ``GGIDThemePicker``
/// next to it to let users restyle.
///
/// ```swift
/// GGIDAuthFlowView(controller: controller, strings: .english)
///     .ggidTheme(controller.themes.theme)
///     .task { await controller.appear() }
/// ```
public struct GGIDAuthFlowView: View {
    @Bindable var controller: GGIDAuthController
    let strings: GGIDAuthStrings
    @Environment(\.ggidTheme) private var theme

    public init(controller: GGIDAuthController, strings: GGIDAuthStrings = .english) {
        self.controller = controller
        self.strings = strings
    }

    public var body: some View {
        GeometryReader { proxy in
            let wide = proxy.size.width >= theme.metrics.wideLayoutBreakpoint && proxy.size.height > 520
            ScrollView {
                if wide {
                    HStack(alignment: .center, spacing: 64) {
                        GGIDHeroPane(strings: strings)
                            .frame(maxWidth: theme.metrics.heroMinWidth)
                            .frame(maxWidth: .infinity)
                        card(horizontalInset: 16)
                            .frame(maxWidth: theme.metrics.cardWidth)
                    }
                    .frame(maxWidth: 1180)
                    .padding(.horizontal, 48)
                    // 12, not more: with the two-line option labels the card is
                    // 687 pt tall, and a 1024 x 768 window leaves 716 pt under
                    // its title bar. Taller padding made the page scroll by a
                    // few points over a card that was otherwise fully visible.
                    .padding(.vertical, GGIDAuthLayout.wideVerticalPadding)
                    .frame(maxWidth: .infinity)
                    .fillingViewport(height: proxy.size.height)
                } else {
                    // Phone: brand lockup over a card that spans the width.
                    VStack(spacing: 24) {
                        GGIDBrandLockup()
                        card(horizontalInset: 0)
                            .frame(maxWidth: theme.metrics.cardWidth)
                    }
                    .padding(.horizontal, 12)
                    .padding(.vertical, 24)
                    .frame(maxWidth: .infinity)
                }
            }
            .scrollBounceBehavior(.basedOnSize)
        }
        // Attached with `.background` on purpose: a background never takes part
        // in the layout of the view it decorates, so the flow is exactly as wide
        // as the screen it is on.
        .background { GGIDMeshBackground() }
        .animation(.snappy(duration: 0.28), value: controller.screen)
    }

    /// The card; `horizontalInset` is the breathing room around it.
    private func card(horizontalInset: CGFloat) -> some View {
        GGIDCard {
            ZStack {
                switch controller.screen {
                case .signIn:
                    GGIDSignInCard(controller: controller, strings: strings)
                        .transition(.opacity.combined(with: .offset(y: 10)))
                case .mfa:
                    GGIDMFACard(controller: controller, strings: strings)
                        .transition(.opacity.combined(with: .offset(y: 10)))
                case .signUp:
                    GGIDSignUpCard(controller: controller, strings: strings)
                        .transition(.opacity.combined(with: .offset(y: 10)))
                case .consent(let consent):
                    GGIDConsentCard(consent: consent, controller: controller, strings: strings)
                        .transition(.opacity.combined(with: .offset(y: 10)))
                case .passwordChangeRequired:
                    GGIDPasswordChangeCard(controller: controller, strings: strings)
                        .transition(.opacity.combined(with: .offset(y: 10)))
                case .signedIn:
                    GGIDProfileCard(controller: controller, strings: strings)
                        .transition(.opacity.combined(with: .offset(y: 10)))
                }
            }
            .id(screenKey)
        }
        .padding(.horizontal, horizontalInset)
    }

    /// Changes whenever the card content changes, so transitions run per screen.
    private var screenKey: String {
        switch controller.screen {
        case .signIn: "sign-in"
        case .mfa(let challenge): "mfa-\(challenge.enrollmentRequired)"
        case .signUp: "sign-up"
        case .consent: "consent"
        case .passwordChangeRequired(let userID): "password-change-\(userID)"
        case .signedIn: "signed-in"
        }
    }
}

/// Brand column of the wide layout: eyebrow, headline, features, legal.
struct GGIDHeroPane: View {
    let strings: GGIDAuthStrings
    @Environment(\.ggidTheme) private var theme

    private var headline: String {
        strings.heroTitle.replacingOccurrences(of: "{brand}", with: theme.brand.name)
    }

    var body: some View {
        let palette = theme.palette
        VStack(alignment: .leading, spacing: 28) {
            GGIDBrandLockup(showsTagline: true)
            VStack(alignment: .leading, spacing: 14) {
                Text(strings.eyebrow)
                    .ggidStyle(theme.typography.eyebrow)
                    .foregroundStyle(Color(palette.accent))
                Text(headline)
                    .font(Font(theme.typography.display))
                    .foregroundStyle(Color(palette.textPrimary))
                    .fixedSize(horizontal: false, vertical: true)
            }
            VStack(alignment: .leading, spacing: 18) {
                ForEach(strings.heroFeatures, id: \.title) { feature in
                    HStack(alignment: .top, spacing: 14) {
                        Image(systemName: feature.systemImage)
                            .font(.system(size: 15, weight: .semibold))
                            .symbolRenderingMode(.hierarchical)
                            .foregroundStyle(Color(palette.accent))
                            .frame(width: 38, height: 38)
                            .background(Circle().fill(Color(palette.accentSoft)))
                        VStack(alignment: .leading, spacing: 3) {
                            Text(feature.title)
                                .font(Font(theme.typography.control).weight(.semibold))
                                .foregroundStyle(Color(palette.textPrimary))
                            Text(feature.detail)
                                .font(Font(theme.typography.caption))
                                .foregroundStyle(Color(palette.textSecondary))
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                }
            }
            if !strings.legal.isEmpty {
                Text(strings.legal)
                    .font(Font(theme.typography.caption))
                    .foregroundStyle(Color(palette.textTertiary))
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }
}

// MARK: - Sign-in

struct GGIDSignInCard: View {
    @Bindable var controller: GGIDAuthController
    let strings: GGIDAuthStrings
    @Environment(\.ggidTheme) private var theme
    @State private var revealsPassword = false
    @FocusState private var focus: Field?

    private enum Field { case username, password }

    var body: some View {
        let palette = theme.palette
        GGIDCardLayout(title: strings.signInTitle, subtitle: strings.signInSubtitle) {
            if let message = controller.message {
                GGIDBanner(message: message, dismiss: { controller.message = nil })
                    .transition(.opacity)
            }
            VStack(alignment: .leading, spacing: 8) {
                GGIDFieldLabel(text: strings.usernameLabel)
                GGIDField(systemImage: "person", focused: focus == .username) {
                    TextField(strings.usernamePlaceholder, text: $controller.username)
                        .textContentType(.username)
                        .focused($focus, equals: .username)
                        .submitLabel(.next)
                        .onSubmit { focus = .password }
                }
            }
            VStack(alignment: .leading, spacing: 8) {
                GGIDFieldLabel(text: strings.passwordLabel)
                GGIDField(systemImage: "lock", focused: focus == .password, trailing: {
                    Button {
                        revealsPassword.toggle()
                    } label: {
                        Image(systemName: revealsPassword ? "eye.slash" : "eye")
                            .font(.system(size: 14, weight: .medium))
                            .foregroundStyle(Color(palette.textTertiary))
                            .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(revealsPassword ? "Hide password" : "Show password")
                }) {
                    Group {
                        if revealsPassword {
                            TextField(strings.passwordPlaceholder, text: $controller.password)
                        } else {
                            SecureField(strings.passwordPlaceholder, text: $controller.password)
                        }
                    }
                    .textContentType(.password)
                    .focused($focus, equals: .password)
                    .submitLabel(.go)
                    .onSubmit { Task { await controller.signIn() } }
                }
            }
            GGIDButton(
                controller.busy ? strings.signingInButton : strings.signInButton,
                systemImage: "arrow.right",
                isLoading: controller.busy
            ) {
                Task { await controller.signIn() }
            }
            .disabled(!controller.canSubmit)
            .opacity(controller.canSubmit || controller.busy ? 1 : 0.6)

            GGIDSignInOptions(options: controller.options.options, inProgressID: controller.optionInProgress, strings: strings) { option in
                Task { await controller.signIn(with: option) }
            }

            footer
        }
        .onAppear {
            if GGIDPlatformTraits.focusesFirstFieldOnAppear, focus == nil {
                focus = .username
            }
        }
    }

    private var footer: some View {
        VStack(spacing: 14) {
            HStack(spacing: 4) {
                Text(strings.noAccountPrompt)
                    .font(Font(theme.typography.caption))
                    .foregroundStyle(Color(theme.palette.textSecondary))
                Button(strings.signUpButton) {
                    controller.showSignUp()
                }
                .buttonStyle(.plain)
                .font(Font(theme.typography.caption).weight(.semibold))
                .foregroundStyle(Color(theme.palette.accent))
            }
            if !strings.legal.isEmpty {
                Text(strings.legal)
                    .font(Font(theme.typography.caption))
                    .foregroundStyle(Color(theme.palette.textTertiary))
                    .multilineTextAlignment(.center)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .frame(maxWidth: .infinity)
    }
}

// MARK: - MFA

struct GGIDMFACard: View {
    @Bindable var controller: GGIDAuthController
    let strings: GGIDAuthStrings
    @Environment(\.ggidTheme) private var theme
    @FocusState private var codeFocused: Bool

    var body: some View {
        let enrollmentRequired = if case .mfa(let challenge) = controller.screen { challenge.enrollmentRequired } else { false }
        GGIDCardLayout(title: strings.mfaTitle, subtitle: strings.mfaSubtitle) {
            if enrollmentRequired {
                GGIDBanner(message: GGIDAuthMessage(title: strings.mfaTitle, message: strings.mfaEnrollmentRequired, style: .info))
            }
            if let message = controller.message {
                GGIDBanner(message: message, dismiss: { controller.message = nil })
            }
            Picker("", selection: $controller.useBackupCode) {
                Text(strings.mfaUseAuthenticator).tag(false)
                Text(strings.mfaUseBackupCode).tag(true)
            }
            .pickerStyle(.segmented)
            .labelsHidden()
            VStack(alignment: .leading, spacing: 8) {
                GGIDFieldLabel(text: strings.mfaCodeLabel)
                GGIDField(systemImage: "lock.shield", focused: codeFocused) {
                    TextField(strings.mfaCodePlaceholder, text: $controller.mfaCode)
                        .textContentType(.oneTimeCode)
                        .ggidNumericKeyboard()
                        .focused($codeFocused)
                        .submitLabel(.go)
                        .onSubmit { Task { await controller.verifyMFA() } }
                        .onChange(of: controller.useBackupCode) { _, backup in
                            controller.mfaCode = ""
                        }
                }
            }
            .animation(.snappy(duration: 0.2), value: controller.useBackupCode)
            GGIDButton(strings.mfaVerifyButton, systemImage: "checkmark.shield", isLoading: controller.busy) {
                Task { await controller.verifyMFA() }
            }
            .disabled(!controller.canVerifyMFA)
            .opacity(controller.canVerifyMFA || controller.busy ? 1 : 0.6)
            GGIDButton(strings.backToSignIn, variant: .quiet, fillsWidth: false) {
                controller.backToSignIn()
            }
            .frame(maxWidth: .infinity)
        }
        .onAppear { codeFocused = true }
    }
}

// MARK: - Consent

struct GGIDConsentCard: View {
    let consent: GGIDClient.ConsentRequest
    @Bindable var controller: GGIDAuthController
    let strings: GGIDAuthStrings
    @Environment(\.ggidTheme) private var theme

    /// Icon per scope family; unknown scopes get a generic seal.
    private func icon(for scope: String) -> String {
        switch scope {
        case "openid": "person.badge.key"
        case "profile": "person.crop.circle"
        case "email": "envelope"
        case "address": "house"
        case "phone": "phone"
        case "offline_access": "arrow.triangle.2.circlepath"
        default: "checkmark.seal"
        }
    }

    var body: some View {
        let palette = theme.palette
        GGIDCardLayout(title: strings.consentTitle, subtitle: consent.clientName ?? consent.clientID ?? "") {
            if let message = controller.message {
                GGIDBanner(message: message, dismiss: { controller.message = nil })
            }
            VStack(spacing: 0) {
                ForEach(consent.requestedScopes, id: \.self) { scope in
                    HStack(alignment: .top, spacing: 12) {
                        Image(systemName: icon(for: scope))
                            .font(.system(size: 14, weight: .semibold))
                            .symbolRenderingMode(.hierarchical)
                            .foregroundStyle(Color(palette.accent))
                            .frame(width: 32, height: 32)
                            .background(RoundedRectangle(cornerRadius: 9, style: .continuous).fill(Color(palette.accentSoft)))
                        VStack(alignment: .leading, spacing: 2) {
                            Text(strings.scopeLabel(scope))
                                .font(Font(theme.typography.control))
                                .foregroundStyle(Color(palette.textPrimary))
                            Text(scope)
                                .font(.system(size: 11, design: .monospaced))
                                .foregroundStyle(Color(palette.textTertiary))
                        }
                        Spacer(minLength: 0)
                    }
                    .padding(.vertical, 10)
                    if scope != consent.requestedScopes.last {
                        Divider().overlay(Color(palette.border))
                    }
                }
            }
            HStack(spacing: 10) {
                GGIDButton(strings.consentDeny, variant: .quiet) {
                    controller.denyConsent()
                }
                GGIDButton(strings.consentAllow, systemImage: "checkmark", isLoading: controller.busy) {
                    Task { await controller.approveConsent() }
                }
                .disabled(controller.busy)
            }
        }
    }
}

// MARK: - Sign-up

struct GGIDSignUpCard: View {
    @Bindable var controller: GGIDAuthController
    let strings: GGIDAuthStrings
    @Environment(\.ggidTheme) private var theme
    @FocusState private var focus: Field?

    private enum Field { case username, email, password }

    var body: some View {
        GGIDCardLayout(title: strings.signUpTitle, subtitle: strings.signUpSubtitle) {
            if let message = controller.message {
                GGIDBanner(message: message, dismiss: { controller.message = nil })
            }
            VStack(alignment: .leading, spacing: 8) {
                GGIDFieldLabel(text: strings.usernameLabel)
                GGIDField(systemImage: "person", invalid: !controller.username.isEmpty && controller.username.count < 3, focused: focus == .username) {
                    TextField(strings.usernamePlaceholder, text: $controller.username)
                        .textContentType(.username)
                        .focused($focus, equals: .username)
                        .submitLabel(.next)
                        .onSubmit { focus = .email }
                }
            }
            VStack(alignment: .leading, spacing: 8) {
                GGIDFieldLabel(text: strings.emailLabel)
                GGIDField(systemImage: "envelope", invalid: !controller.email.isEmpty && !controller.email.contains("@"), focused: focus == .email) {
                    TextField(strings.emailPlaceholder, text: $controller.email)
                        .textContentType(.emailAddress)
                        .ggidEmailKeyboard()
                        .focused($focus, equals: .email)
                        .submitLabel(.next)
                        .onSubmit { focus = .password }
                }
            }
            VStack(alignment: .leading, spacing: 8) {
                GGIDFieldLabel(text: strings.passwordLabel)
                GGIDField(systemImage: "lock", invalid: !controller.signUpPassword.isEmpty && controller.signUpPassword.count < 8, focused: focus == .password) {
                    SecureField(strings.passwordPlaceholder, text: $controller.signUpPassword)
                        .textContentType(.newPassword)
                        .focused($focus, equals: .password)
                        .submitLabel(.go)
                        .onSubmit { Task { await controller.signUp() } }
                }
            }
            if !controller.signUpPassword.isEmpty && controller.signUpPassword.count < 8 {
                Text(strings.passwordTooShort)
                    .font(Font(theme.typography.caption))
                    .foregroundStyle(Color(theme.palette.error))
            }
            GGIDButton(controller.busy ? strings.creatingAccountButton : strings.createAccountButton, systemImage: "person.badge.plus", isLoading: controller.busy) {
                Task { await controller.signUp() }
            }
            .disabled(!controller.canCreateAccount)
            .opacity(controller.canCreateAccount || controller.busy ? 1 : 0.6)
            GGIDButton(strings.backToSignIn, variant: .quiet, fillsWidth: false) {
                controller.backToSignIn()
            }
            .frame(maxWidth: .infinity)
        }
        .onAppear {
            if GGIDPlatformTraits.focusesFirstFieldOnAppear { focus = .username }
        }
    }
}

// MARK: - Password change required

struct GGIDPasswordChangeCard: View {
    @Bindable var controller: GGIDAuthController
    let strings: GGIDAuthStrings
    @Environment(\.ggidTheme) private var theme

    var body: some View {
        GGIDCardLayout(title: strings.passwordChangeTitle, subtitle: strings.passwordChangeBody) {
            Image(systemName: "key.radiowaves.forward")
                .font(.system(size: 34, weight: .regular))
                .symbolRenderingMode(.hierarchical)
                .foregroundStyle(Color(theme.palette.accent))
                .frame(maxWidth: .infinity)
                .padding(.vertical, 6)
                .accessibilityHidden(true)
            GGIDButton(strings.backToSignIn, systemImage: "arrow.uturn.backward") {
                controller.backToSignIn()
            }
        }
    }
}

// MARK: - Profile

struct GGIDProfileCard: View {
    @Bindable var controller: GGIDAuthController
    let strings: GGIDAuthStrings
    @Environment(\.ggidTheme) private var theme

    var body: some View {
        let palette = theme.palette
        GGIDCardLayout(title: strings.signedInTitle, subtitle: controller.profile.map { $0.name ?? $0.email ?? $0.subject } ?? strings.profileUnavailable) {
            if let message = controller.message {
                GGIDBanner(message: message, dismiss: { controller.message = nil })
            }
            if controller.profileUnavailable {
                GGIDBanner(message: GGIDAuthMessage(title: strings.signedInTitle, message: strings.profileUnavailable, style: .info))
            }
            HStack(spacing: 16) {
                GGIDAvatar(name: controller.profile?.name ?? controller.profile?.email ?? controller.username)
                VStack(alignment: .leading, spacing: 4) {
                    if let profile = controller.profile {
                        if let email = profile.email {
                            Text(email)
                                .font(Font(theme.typography.control))
                                .foregroundStyle(Color(palette.textPrimary))
                                .textSelection(.enabled)
                        }
                        GGIDChip(
                            text: (profile.emailVerified ?? false) ? strings.verifiedBadge : strings.unverifiedBadge,
                            systemImage: (profile.emailVerified ?? false) ? "checkmark.seal.fill" : "clock",
                            tint: (profile.emailVerified ?? false) ? .success : .accent
                        )
                    }
                }
                Spacer(minLength: 0)
            }
            VStack(spacing: 0) {
                row(label: strings.accountLabel, value: controller.profile?.preferredUsername ?? controller.username)
                Divider().overlay(Color(palette.border))
                row(label: strings.tenantLabel, value: controller.profile?.tenantID ?? controller.client.config.tenantID)
                Divider().overlay(Color(palette.border))
                row(label: strings.sessionLabel, value: sessionSummary)
            }
            .padding(.horizontal, 14)
            .background(RoundedRectangle(cornerRadius: theme.metrics.controlRadius, style: .continuous).fill(Color(palette.surfaceElevated)))
            GGIDButton(strings.signOutButton, systemImage: "rectangle.portrait.and.arrow.right", variant: .destructive) {
                Task { await controller.signOut() }
            }
        }
    }

    private var sessionSummary: String {
        guard let session = controller.client.currentSession() else { return "—" }
        let provider = session.signInProvider.map { " · \($0)" } ?? ""
        let minutes = max(0, Int(session.expiresAt.timeIntervalSinceNow / 60))
        return "\(minutes) min\(provider)"
    }

    private func row(label: String, value: String) -> some View {
        HStack {
            Text(label)
                .font(Font(theme.typography.caption))
                .foregroundStyle(Color(theme.palette.textSecondary))
            Spacer(minLength: 8)
            Text(value)
                .font(Font(theme.typography.caption).weight(.medium))
                .foregroundStyle(Color(theme.palette.textPrimary))
                .lineLimit(1)
                .truncationMode(.middle)
                .textSelection(.enabled)
        }
        .padding(.vertical, 10)
        .accessibilityElement(children: .combine)
    }
}
