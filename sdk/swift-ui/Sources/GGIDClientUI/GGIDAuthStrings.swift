import Foundation
import GGIDClient

/// Every user-visible string of the UI kit, in one value type, so an app can
/// ship its own wording or language. `english` and `zhHans` are provided;
/// `GGIDAuthView` takes a `strings` parameter.
public struct GGIDAuthStrings: Sendable, Equatable {
    // Hero
    public var eyebrow: String
    public var heroTitle: String
    public var heroFeatures: [HeroFeature]
    // Sign-in
    public var signInTitle: String
    public var signInSubtitle: String
    public var usernameLabel: String
    public var usernamePlaceholder: String
    public var passwordLabel: String
    public var passwordPlaceholder: String
    public var signInButton: String
    public var signingInButton: String
    public var noAccountPrompt: String
    public var signUpButton: String
    public var haveAccountPrompt: String
    public var backToSignIn: String
    public var legal: String
    // Sign-up
    public var signUpTitle: String
    public var signUpSubtitle: String
    public var emailLabel: String
    public var emailPlaceholder: String
    public var createAccountButton: String
    public var creatingAccountButton: String
    // MFA
    public var mfaTitle: String
    public var mfaSubtitle: String
    public var mfaCodeLabel: String
    public var mfaCodePlaceholder: String
    public var mfaVerifyButton: String
    public var mfaUseBackupCode: String
    public var mfaUseAuthenticator: String
    public var mfaEnrollmentRequired: String
    // Consent
    public var consentTitle: String
    public var consentAllow: String
    public var consentDeny: String
    // Signed in
    public var signedInTitle: String
    public var signOutButton: String
    public var signedOutNotice: String
    public var profileUnavailable: String
    public var accountLabel: String
    public var tenantLabel: String
    public var sessionLabel: String
    public var verifiedBadge: String
    public var unverifiedBadge: String
    public var passwordChangeTitle: String
    public var passwordChangeBody: String
    // Validation
    public var usernameRequired: String
    public var passwordRequired: String
    public var emailRequired: String
    public var emailInvalid: String
    public var passwordTooShort: String
    public var codeRequired: String
    // Errors - `GGIDError` is mapped to a title + message here.
    public var errorTitle: String
    public var genericError: String
    public var networkError: String
    public var sessionExpired: String
    public var serverError: String
    public var invalidResponse: String
    public var storageError: String
    public var invalidConfiguration: String
    public var invalidState: String
    public var unknownClient: String
    public var passwordGrantUnavailable: String
    public var invalidMFACode: String
    public var ticketRejected: String
    public var accountExists: String
    public var weakPassword: String
    public var registrationDisabled: String
    public var emailDomainNotAllowed: String
    public var featureUnavailable: String
    public var remainingAttempts: String       // "%d attempts left"
    public var accountLocked: String          // "Try again in %@"
    public var rateLimited: String            // "Too many attempts. Try again in %@"
    public var invalidInput: String
    // Sign-in options (social connectors, passkey) - rendered on demand.
    public var orContinueWith: String         // "or continue with"
    public var passkeyUnavailable: String      // shown when the passkey tile has no app handler
    public var continueWith: String           // "Continue with %@" (provider display name)
    public var signInWithApple: String        // Apple's button wording, exactly
    public var passkeyButton: String          // "Continue with a passkey"
    public var enterpriseSSO: String          // fallback label for unknown connectors
    public var accountCreated: String         // notice after a successful sign-up
    public var socialUnavailable: String
    public var socialCancelled: String
    public var socialFailed: String           // "%@" is the provider's error code
    public var scopeLabels: [String: String]  // scope -> human name (consent screen)

    public struct HeroFeature: Sendable, Equatable {
        public let systemImage: String
        public let title: String
        public let detail: String

        public init(systemImage: String, title: String, detail: String) {
            self.systemImage = systemImage
            self.title = title
            self.detail = detail
        }
    }

    public init(
        eyebrow: String, heroTitle: String, heroFeatures: [HeroFeature],
        signInTitle: String, signInSubtitle: String, usernameLabel: String, usernamePlaceholder: String,
        passwordLabel: String, passwordPlaceholder: String, signInButton: String, signingInButton: String,
        noAccountPrompt: String, signUpButton: String, haveAccountPrompt: String, backToSignIn: String, legal: String,
        signUpTitle: String, signUpSubtitle: String, emailLabel: String, emailPlaceholder: String,
        createAccountButton: String, creatingAccountButton: String,
        mfaTitle: String, mfaSubtitle: String, mfaCodeLabel: String, mfaCodePlaceholder: String, mfaVerifyButton: String,
        mfaUseBackupCode: String, mfaUseAuthenticator: String, mfaEnrollmentRequired: String,
        consentTitle: String, consentAllow: String, consentDeny: String,
        signedInTitle: String, signOutButton: String, signedOutNotice: String, profileUnavailable: String,
        accountLabel: String, tenantLabel: String, sessionLabel: String, verifiedBadge: String, unverifiedBadge: String,
        passwordChangeTitle: String, passwordChangeBody: String,
        usernameRequired: String, passwordRequired: String, emailRequired: String, emailInvalid: String,
        passwordTooShort: String, codeRequired: String,
        errorTitle: String, genericError: String, networkError: String, sessionExpired: String, serverError: String,
        invalidResponse: String, storageError: String, invalidConfiguration: String, invalidState: String,
        unknownClient: String, passwordGrantUnavailable: String, invalidMFACode: String, ticketRejected: String,
        accountExists: String, weakPassword: String, registrationDisabled: String, emailDomainNotAllowed: String,
        featureUnavailable: String, remainingAttempts: String, accountLocked: String, rateLimited: String,
        invalidInput: String,
        orContinueWith: String = "or continue with",
        passkeyUnavailable: String = "Passkey sign-in isn't set up in this app yet.",
        continueWith: String = "Continue with %@",
        signInWithApple: String = "Sign in with Apple",
        passkeyButton: String = "Continue with a passkey",
        enterpriseSSO: String = "Single sign-on",
        accountCreated: String = "Account created. You can sign in now.",
        socialUnavailable: String = "This sign-in option is not set up for this app.",
        socialCancelled: String = "Sign-in was cancelled.",
        socialFailed: String = "The provider refused the sign-in (%@).",
        scopeLabels: [String: String] = GGIDAuthStrings.englishScopeLabels
    ) {
        self.eyebrow = eyebrow
        self.heroTitle = heroTitle
        self.heroFeatures = heroFeatures
        self.signInTitle = signInTitle
        self.signInSubtitle = signInSubtitle
        self.usernameLabel = usernameLabel
        self.usernamePlaceholder = usernamePlaceholder
        self.passwordLabel = passwordLabel
        self.passwordPlaceholder = passwordPlaceholder
        self.signInButton = signInButton
        self.signingInButton = signingInButton
        self.noAccountPrompt = noAccountPrompt
        self.signUpButton = signUpButton
        self.haveAccountPrompt = haveAccountPrompt
        self.backToSignIn = backToSignIn
        self.legal = legal
        self.signUpTitle = signUpTitle
        self.signUpSubtitle = signUpSubtitle
        self.emailLabel = emailLabel
        self.emailPlaceholder = emailPlaceholder
        self.createAccountButton = createAccountButton
        self.creatingAccountButton = creatingAccountButton
        self.mfaTitle = mfaTitle
        self.mfaSubtitle = mfaSubtitle
        self.mfaCodeLabel = mfaCodeLabel
        self.mfaCodePlaceholder = mfaCodePlaceholder
        self.mfaVerifyButton = mfaVerifyButton
        self.mfaUseBackupCode = mfaUseBackupCode
        self.mfaUseAuthenticator = mfaUseAuthenticator
        self.mfaEnrollmentRequired = mfaEnrollmentRequired
        self.consentTitle = consentTitle
        self.consentAllow = consentAllow
        self.consentDeny = consentDeny
        self.signedInTitle = signedInTitle
        self.signOutButton = signOutButton
        self.signedOutNotice = signedOutNotice
        self.profileUnavailable = profileUnavailable
        self.accountLabel = accountLabel
        self.tenantLabel = tenantLabel
        self.sessionLabel = sessionLabel
        self.verifiedBadge = verifiedBadge
        self.unverifiedBadge = unverifiedBadge
        self.passwordChangeTitle = passwordChangeTitle
        self.passwordChangeBody = passwordChangeBody
        self.usernameRequired = usernameRequired
        self.passwordRequired = passwordRequired
        self.emailRequired = emailRequired
        self.emailInvalid = emailInvalid
        self.passwordTooShort = passwordTooShort
        self.codeRequired = codeRequired
        self.errorTitle = errorTitle
        self.genericError = genericError
        self.networkError = networkError
        self.sessionExpired = sessionExpired
        self.serverError = serverError
        self.invalidResponse = invalidResponse
        self.storageError = storageError
        self.invalidConfiguration = invalidConfiguration
        self.invalidState = invalidState
        self.unknownClient = unknownClient
        self.passwordGrantUnavailable = passwordGrantUnavailable
        self.invalidMFACode = invalidMFACode
        self.ticketRejected = ticketRejected
        self.accountExists = accountExists
        self.weakPassword = weakPassword
        self.registrationDisabled = registrationDisabled
        self.emailDomainNotAllowed = emailDomainNotAllowed
        self.featureUnavailable = featureUnavailable
        self.remainingAttempts = remainingAttempts
        self.accountLocked = accountLocked
        self.rateLimited = rateLimited
        self.invalidInput = invalidInput
        self.orContinueWith = orContinueWith
        self.passkeyUnavailable = passkeyUnavailable
        self.continueWith = continueWith
        self.signInWithApple = signInWithApple
        self.passkeyButton = passkeyButton
        self.enterpriseSSO = enterpriseSSO
        self.accountCreated = accountCreated
        self.socialUnavailable = socialUnavailable
        self.socialCancelled = socialCancelled
        self.socialFailed = socialFailed
        self.scopeLabels = scopeLabels
    }

    /// Scope names shown on the consent screen, English.
    public static let englishScopeLabels: [String: String] = [
        "openid": "Sign you in",
        "profile": "Read your basic profile",
        "email": "Read your email address",
        "address": "Read your address",
        "phone": "Read your phone number",
        "offline_access": "Keep you signed in between sessions",
    ]

    /// Scope names shown on the consent screen, Simplified Chinese.
    public static let zhScopeLabels: [String: String] = [
        "openid": "用于登录",
        "profile": "读取基本资料",
        "email": "读取电子邮箱",
        "address": "读取地址信息",
        "phone": "读取电话号码",
        "offline_access": "在会话之间保持登录",
    ]

    /// Human name of a scope for the consent screen; unknown scopes are
    /// shown verbatim (the user must still see what is requested).
    public func scopeLabel(_ scope: String) -> String {
        scopeLabels[scope] ?? scope
    }

    /// Title of a sign-in option button: Apple's fixed wording, otherwise
    /// "Continue with <provider>".
    public func signInOptionTitle(provider: GGIDSocialProvider, connectorName: String? = nil) -> String {
        switch provider {
        case .apple: signInWithApple
        case .enterprise: connectorName ?? enterpriseSSO
        default: String(format: continueWith, provider.displayName)
        }
    }

    /// Title + message for an error, with a countdown formatted in when the
    /// server sent one.
    public func message(for error: GGIDError, now: Date = Date()) -> GGIDAuthMessage {
        switch error {
        case .invalidCredentials(let remaining):
            let detail = remaining.map { String(format: remainingAttempts, $0) } ?? ""
            return GGIDAuthMessage(title: signInTitle, message: [genericError, detail].filter { !$0.isEmpty }.joined(separator: " "), style: .error, retryAfter: nil)
        case .socialSignInUnavailable:
            return GGIDAuthMessage(title: errorTitle, message: socialUnavailable, style: .info)
        case .socialSignInCancelled:
            return GGIDAuthMessage(title: errorTitle, message: socialCancelled, style: .info)
        case .socialSignInFailed(let code, let description):
            let text = description.flatMap { $0.isEmpty ? nil : $0 } ?? String(format: socialFailed, code ?? "error")
            return GGIDAuthMessage(title: errorTitle, message: text, style: .error)
        case .rateLimited(let retryAfter):
            return GGIDAuthMessage(title: errorTitle, message: String(format: rateLimited, Self.countdown(retryAfter, now: now)), style: .error, retryAfter: retryAfter)
        case .accountLocked(let retryAfter):
            return GGIDAuthMessage(title: errorTitle, message: String(format: accountLocked, Self.countdown(retryAfter, now: now)), style: .error, retryAfter: retryAfter)
        case .invalidMFACode:
            return GGIDAuthMessage(title: mfaTitle, message: invalidMFACode, style: .error)
        case .authTicketRejected:
            return GGIDAuthMessage(title: errorTitle, message: ticketRejected, style: .error)
        case .alreadyExists:
            return GGIDAuthMessage(title: signUpTitle, message: accountExists, style: .error)
        case .weakPassword:
            return GGIDAuthMessage(title: signUpTitle, message: weakPassword, style: .error)
        case .registrationDisabled:
            return GGIDAuthMessage(title: signUpTitle, message: registrationDisabled, style: .info)
        case .emailDomainNotAllowed:
            return GGIDAuthMessage(title: signUpTitle, message: emailDomainNotAllowed, style: .error)
        case .featureUnavailable(let what) where what.localizedCaseInsensitiveContains("password"):
            // The client is not allowed the password grant.
            return GGIDAuthMessage(title: errorTitle, message: passwordGrantUnavailable, style: .error)
        case .clientRejected:
            return GGIDAuthMessage(title: errorTitle, message: unknownClient, style: .error)
        case .sessionExpired:
            return GGIDAuthMessage(title: errorTitle, message: sessionExpired, style: .info)
        case .invalidState:
            return GGIDAuthMessage(title: errorTitle, message: invalidState, style: .error)
        case .network:
            return GGIDAuthMessage(title: errorTitle, message: networkError, style: .error)
        case .storage:
            return GGIDAuthMessage(title: errorTitle, message: storageError, style: .error)
        case .invalidResponse:
            return GGIDAuthMessage(title: errorTitle, message: invalidResponse, style: .error)
        case .invalidInput(let reason):
            return GGIDAuthMessage(title: errorTitle, message: reason.isEmpty ? invalidInput : reason, style: .error)
        case .invalidRequest(let description):
            return GGIDAuthMessage(title: errorTitle, message: description.isEmpty ? genericError : description, style: .error)
        case .serverError(let status, let requestID):
            var text = serverError
            if status > 0 { text += " (HTTP \(status))" }
            if let requestID, !requestID.isEmpty { text += " · \(requestID)" }
            return GGIDAuthMessage(title: errorTitle, message: text, style: .error)
        case .featureUnavailable(let what):
            return GGIDAuthMessage(title: errorTitle, message: "\(featureUnavailable): \(what)", style: .info)
        case .invalidConfiguration(let reason):
            return GGIDAuthMessage(title: errorTitle, message: reason.isEmpty ? invalidConfiguration : reason, style: .error)
        }
    }

    /// "1:58" for a remaining interval.
    public static func countdown(_ interval: TimeInterval?, now: Date = Date()) -> String {
        guard let interval, interval > 0 else { return "0:00" }
        let seconds = Int(interval.rounded(.up))
        return String(format: "%d:%02d", seconds / 60, seconds % 60)
    }

    // MARK: - Presets

    public static let english = GGIDAuthStrings(
        eyebrow: "Secure access",
        heroTitle: "Welcome to {brand}",
        heroFeatures: [
            .init(systemImage: "lock.shield", title: "Protected sessions", detail: "Tokens stay on this device, in the system keychain."),
            .init(systemImage: "person.crop.circle.badge.checkmark", title: "One identity", detail: "The same account on every device and platform."),
            .init(systemImage: "clock.arrow.circlepath", title: "Always current", detail: "Sessions refresh silently; you only sign in when it matters."),
        ],
        signInTitle: "Sign in",
        signInSubtitle: "Use your organization account to continue.",
        usernameLabel: "Username",
        usernamePlaceholder: "name@company.com",
        passwordLabel: "Password",
        passwordPlaceholder: "Your password",
        signInButton: "Continue",
        signingInButton: "Signing in…",
        noAccountPrompt: "New here?",
        signUpButton: "Create an account",
        haveAccountPrompt: "Already registered?",
        backToSignIn: "Back to sign in",
        legal: "By continuing you agree to the terms of use and privacy policy.",
        signUpTitle: "Create your account",
        signUpSubtitle: "Registration is open for your organization.",
        emailLabel: "Email",
        emailPlaceholder: "you@company.com",
        createAccountButton: "Create account",
        creatingAccountButton: "Creating…",
        mfaTitle: "Two-step verification",
        mfaSubtitle: "Enter the 6-digit code from your authenticator app.",
        mfaCodeLabel: "Verification code",
        mfaCodePlaceholder: "123 456",
        mfaVerifyButton: "Verify and continue",
        mfaUseBackupCode: "Use a backup code instead",
        mfaUseAuthenticator: "Use the authenticator app",
        mfaEnrollmentRequired: "Your organization requires a second factor. Set one up in your account settings before signing in.",
        consentTitle: "Allow access",
        consentAllow: "Allow",
        consentDeny: "Not now",
        signedInTitle: "You're signed in",
        signOutButton: "Sign out",
        signedOutNotice: "You have been signed out.",
        profileUnavailable: "Profile details are unavailable right now.",
        accountLabel: "Account",
        tenantLabel: "Organization",
        sessionLabel: "Session",
        verifiedBadge: "Verified",
        unverifiedBadge: "Unverified",
        passwordChangeTitle: "Password change required",
        passwordChangeBody: "Please update your password before continuing.",
        usernameRequired: "Enter your username.",
        passwordRequired: "Enter your password.",
        emailRequired: "Enter your email address.",
        emailInvalid: "That email address doesn't look right.",
        passwordTooShort: "Use at least 8 characters with a digit and upper and lower case letters.",
        codeRequired: "Enter the verification code.",
        errorTitle: "Couldn't sign in",
        genericError: "Username or password is incorrect.",
        networkError: "No connection to the server. Check your network and try again.",
        sessionExpired: "Your session has expired. Sign in again.",
        serverError: "The server could not complete the request.",
        invalidResponse: "The server sent an unexpected response.",
        storageError: "The session could not be saved on this device.",
        invalidConfiguration: "This app's sign-in configuration is incomplete.",
        invalidState: "The sign-in response could not be verified. Please try again.",
        unknownClient: "This app is not registered for sign-in. Contact your administrator.",
        passwordGrantUnavailable: "Direct sign-in is not enabled for this app. Use the web sign-in instead.",
        invalidMFACode: "That code is not valid. Check the time on your device and try again.",
        ticketRejected: "Your sign-in ticket expired. Start again.",
        accountExists: "An account with that name or email already exists.",
        weakPassword: "Choose a stronger password.",
        registrationDisabled: "Self-service registration is turned off for your organization. Contact an administrator.",
        emailDomainNotAllowed: "Registration is limited to your organization's email addresses.",
        featureUnavailable: "Not available here",
        remainingAttempts: "%d attempts left.",
        accountLocked: "This account is temporarily locked. Try again in %@.",
        rateLimited: "Too many attempts. Try again in %@.",
        invalidInput: "Check the highlighted fields.",
        orContinueWith: "or continue with",
        passkeyUnavailable: "Passkey sign-in isn't set up in this app yet.",
        continueWith: "Continue with %@",
        signInWithApple: "Sign in with Apple",
        passkeyButton: "Continue with a passkey",
        enterpriseSSO: "Single sign-on",
        accountCreated: "Account created. You can sign in now.",
        socialUnavailable: "This sign-in option is not set up for this app.",
        socialCancelled: "Sign-in was cancelled.",
        socialFailed: "The provider refused the sign-in (%@).",
        scopeLabels: GGIDAuthStrings.englishScopeLabels
    )

    public static let zhHans = GGIDAuthStrings(
        eyebrow: "安全访问",
        heroTitle: "欢迎使用{brand}",
        heroFeatures: [
            .init(systemImage: "lock.shield", title: "会话受保护", detail: "令牌仅保存在本设备的系统钥匙串中。"),
            .init(systemImage: "person.crop.circle.badge.checkmark", title: "统一身份", detail: "同一账号，跨设备跨平台通用。"),
            .init(systemImage: "clock.arrow.circlepath", title: "自动续期", detail: "会话静默刷新，仅在必要时重新登录。"),
        ],
        signInTitle: "登录",
        signInSubtitle: "使用您的组织账号继续。",
        usernameLabel: "用户名",
        usernamePlaceholder: "name@company.com",
        passwordLabel: "密码",
        passwordPlaceholder: "请输入密码",
        signInButton: "继续",
        signingInButton: "正在登录…",
        noAccountPrompt: "还没有账号？",
        signUpButton: "注册账号",
        haveAccountPrompt: "已有账号？",
        backToSignIn: "返回登录",
        legal: "继续即表示您同意使用条款和隐私政策。",
        signUpTitle: "创建账号",
        signUpSubtitle: "您的组织已开放注册。",
        emailLabel: "邮箱",
        emailPlaceholder: "you@company.com",
        createAccountButton: "创建账号",
        creatingAccountButton: "正在创建…",
        mfaTitle: "两步验证",
        mfaSubtitle: "请输入验证器应用中的 6 位验证码。",
        mfaCodeLabel: "验证码",
        mfaCodePlaceholder: "123 456",
        mfaVerifyButton: "验证并继续",
        mfaUseBackupCode: "改用备用码",
        mfaUseAuthenticator: "使用验证器应用",
        mfaEnrollmentRequired: "您的组织要求启用第二因素，请先在账号设置中完成绑定。",
        consentTitle: "授权访问",
        consentAllow: "允许",
        consentDeny: "暂不",
        signedInTitle: "已登录",
        signOutButton: "退出登录",
        signedOutNotice: "您已退出登录。",
        profileUnavailable: "暂时无法获取个人信息。",
        accountLabel: "账号",
        tenantLabel: "组织",
        sessionLabel: "会话",
        verifiedBadge: "已验证",
        unverifiedBadge: "未验证",
        passwordChangeTitle: "需要修改密码",
        passwordChangeBody: "请先更新密码后再继续。",
        usernameRequired: "请输入用户名。",
        passwordRequired: "请输入密码。",
        emailRequired: "请输入邮箱地址。",
        emailInvalid: "邮箱格式不正确。",
        passwordTooShort: "密码至少 8 位，需包含数字、大小写字母。",
        codeRequired: "请输入验证码。",
        errorTitle: "无法登录",
        genericError: "用户名或密码不正确。",
        networkError: "无法连接服务器，请检查网络后重试。",
        sessionExpired: "会话已过期，请重新登录。",
        serverError: "服务器暂时无法完成请求。",
        invalidResponse: "服务器返回了意外的响应。",
        storageError: "无法在本设备保存会话。",
        invalidConfiguration: "此应用的登录配置不完整。",
        invalidState: "无法校验登录响应，请重试。",
        unknownClient: "此应用尚未注册登录，请联系管理员。",
        passwordGrantUnavailable: "此应用未开通直接登录，请使用网页登录。",
        invalidMFACode: "验证码无效，请检查设备时间后重试。",
        ticketRejected: "登录票据已过期，请重新开始。",
        accountExists: "该用户名或邮箱已被注册。",
        weakPassword: "密码强度不足。",
        registrationDisabled: "您的组织已关闭自助注册，请联系管理员。",
        emailDomainNotAllowed: "仅限组织邮箱地址注册。",
        featureUnavailable: "此功能不可用",
        remainingAttempts: "剩余 %d 次尝试。",
        accountLocked: "账号已被临时锁定，请在 %@ 后重试。",
        rateLimited: "尝试次数过多，请在 %@ 后重试。",
        invalidInput: "请检查标红的输入项。",
        orContinueWith: "或使用以下方式登录",
        passkeyUnavailable: "此应用尚未接入通行密钥登录。",
        continueWith: "通过 %@ 继续",
        signInWithApple: "通过 Apple 登录",
        passkeyButton: "使用通行密钥登录",
        enterpriseSSO: "单点登录",
        accountCreated: "账号已创建，现在可以登录了。",
        socialUnavailable: "此应用尚未配置该登录方式。",
        socialCancelled: "已取消登录。",
        socialFailed: "身份提供方拒绝了登录（%@）。",
        scopeLabels: GGIDAuthStrings.zhScopeLabels
    )
}

/// A message shown in a banner: validation, server error, or notice.
public struct GGIDAuthMessage: Sendable, Equatable {
    public enum Style: Sendable, Equatable { case error, info, success }
    public var title: String
    public var message: String
    public var style: Style
    /// Seconds the action is blocked for (rate limit / lockout).
    public var retryAfter: TimeInterval?

    public init(title: String, message: String, style: Style, retryAfter: TimeInterval? = nil) {
        self.title = title
        self.message = message
        self.style = style
        self.retryAfter = retryAfter
    }

    public var systemImage: String {
        switch style {
        case .error: "exclamationmark.triangle.fill"
        case .info: "info.circle.fill"
        case .success: "checkmark.circle.fill"
        }
    }
}
