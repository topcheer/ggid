# GGIDClientUI - SwiftUI sign-in kit

Ready-made, themeable sign-in screens for GGID on top of the core
[`GGIDClient`](../swift/README.md): sign-in (credentials, passkey tile and the
tenant's social connectors), MFA, consent, sign-up, password-change notice and
profile. Six built-in themes, light / dark appearance, English and Simplified
Chinese wording, and a scripted demo app (VirtualCourt) that shows every screen
offline.

SwiftPM, Swift 6 language mode, no third-party dependencies.

| | |
|---|---|
| Swift toolchain | 6.0+ |
| Platforms | iOS 17+, macOS 15+ (the screens use `Observation`) |
| Depends on | `sdk/swift` (`GGIDClient`, `GGIDTheme`) |
| Tests | 27 unit tests, no network (`swift test`) |

Apps on an older deployment target use the core package alone (iOS 15+ /
macOS 13+) and draw their own screens.

## Installation

The package is `sdk/swift-ui` of this repository and depends on the sibling
`sdk/swift` by relative path, so both folders must keep their relative
positions (a checkout, a submodule or a vendored copy of `sdk/`):

```swift
dependencies: [
    .package(path: "../ggid/sdk/swift-ui")
]
// app target: .product(name: "GGIDClientUI", package: "swift-ui")
```

In Xcode: `File > Add Package Dependencies... > Add Local...` and select
`sdk/swift-ui`; Xcode resolves the core package through it.

## Quick start

```swift
import SwiftUI
import GGIDClient
import GGIDClientUI
import GGIDTheme

@main
struct VirtualCourtApp: App {
    @State private var themes = GGIDThemeController(brand: .virtualCourt)
    @State private var controller: GGIDAuthController

    init() {
        var config = GGIDConfig.production(
            clientID: "gcid_...", tenantID: "...",
            flow: .authorizationCode(redirectURI: "https://app.example.com/oauth/callback"))
        config.socialRedirectURI = "virtualcourt://oauth/callback"   // social sign-in
        let client = try! GGIDClient(config: config)
        _controller = State(initialValue: GGIDAuthController(client: client))
    }

    var body: some Scene {
        WindowGroup {
            GGIDAuthFlowView(controller: controller, strings: .english)
                .ggidTheme(themes.theme)                 // palette, typography, metrics
                .ggidReadsAppearance()                   // light / dark / system
                .preferredColorScheme(themes.appearance.colorScheme)
                .environment(\.locale, .init(identifier: "zh-Hans"))   // with strings: .zhHans
        }
    }
}
```

`GGIDAuthFlowView` switches between the screens of `controller.screen`
(`signIn`, `mfa`, `signUp`, `consent`, `passwordChangeRequired`, `signedIn`)
and keeps the card layout, fields, buttons and banners identical across them.

## The controller

`GGIDAuthController` is `@Observable`; it owns the form state and talks to the
client. Drive it programmatically or bind the fields to your own views:

| Member | What it does |
|---|---|
| `appear() async` | restores a stored session (loads the profile) and loads the tenant's sign-in options |
| `username`, `password`, `email`, `signUpPassword`, `mfaCode`, `useBackupCode` | form state; `password` is cleared as soon as a sign-in ends |
| `signIn() async` / `verifyMFA() async` / `approveConsent() async` / `denyConsent()` | credential flow steps |
| `signIn(with: GGIDSignInOption) async` | a connector or passkey tile: social connectors run the SDK's browser flow, `.passkey` calls `onPasskey` |
| `showSignUp()`, `backToSignIn()`, `signUp() async` | self-service registration |
| `signOut() async` | revokes the session and returns to the sign-in screen |
| `loadProfile() async` | `GET /userinfo` (or `/api/v1/auth/me` for a social session) |
| `screen`, `message`, `busy`, `optionInProgress`, `profile`, `profileUnavailable`, `isSignedIn` | view state (read-only) |
| `onPasskey`, `webAuthenticationSession`, `onSignedIn`, `onSignedOut` | app hooks |
| `strings`, `options` | wording and the sign-in options model |

```swift
controller.onSignedIn = { session in ... }            // navigate to the app
controller.onSignedOut = { ... }
controller.onPasskey = { await self.runPasskeyRequest() }   // ASAuthorization
controller.webAuthenticationSession = MyInAppBrowser()      // GGIDWebAuthenticationSession
```

## Sign-in options, rendered on demand

`GGIDSignInOptionsModel` fetches `GET /api/v1/auth/social/connectors` once per
issuer and tenant and exposes `options: [GGIDSignInOption]`:

- `.passkey` only when `passkeyEnabled` is `true` (the app performs the
  assertion itself; without an `onPasskey` handler the tile explains that).
- `.social(GGIDSocialConnector)` for every connector the tenant enabled -
  nothing is invented, nothing the tenant did not configure is shown.
- Sign in with Apple is dropped automatically off Apple devices
  (`appleAvailable`); set it explicitly to override.
- No `socialRedirectURI` on the configuration: no request is made and the
  row stays empty.

`GGIDSignInOptions(options:inProgressID:strings:action:)` draws the row: an
"or continue with" divider, then brand tiles (Apple mark, Google "G", the
Microsoft / GitHub / GitLab marks, an enterprise glyph for SSO connectors, a
passkey glyph). The tiles sit on one row when they all fit and otherwise wrap
into columns - three, two, then one per row - as the card gets narrower; on a
phone every tile spans the card. A label that does not fit wraps to a second
line instead of being cut off.
`GGIDProviderIcon(_:size:)` and `GGIDPasskeyIcon(size:)` are public for use in
your own rows.

## Themes

`GGIDTheme` (from `GGIDTheme`) is a Codable value: palette, typography,
metrics, brand (`name`, `tagline`, mark: `.scales`, `.shield`, `.rings`,
`.monogram("VC")` or `.symbol("hammer")`) and appearance. Six themes are
built in - `virtualCourt`, `porcelain`, `noir`, `aurora`, `sandstone`,
`ocean` - and any of them can be loaded from JSON the server or a designer
hands over:

```swift
let themes = GGIDThemeController(brand: GGIDBrand(name: "VirtualCourt", tagline: "...", mark: .scales))
themes.install(try GGIDTheme.decode(jsonData))   // adds (or replaces by id) and selects
themes.select("noir")
themes.appearance = .dark                         // persisted in UserDefaults
GGIDThemePicker(themes)                           // ready-made picker for a settings screen
```

SwiftUI helpers: `Color(GGIDColor)` (dynamic light / dark), `Font(GGIDTextStyle)`,
`.ggidTheme(theme)`, `.ggidReadsAppearance()`, `GGIDAppearance.colorScheme`.

## Wording

`GGIDAuthStrings` carries every visible string (titles, field labels, button
titles, error messages, scope descriptions). Presets: `.english` and
`.zhHans`; both cover the same keys (a unit test pins that). Pass another
value to `GGIDAuthController(client:options:strings:)` or
`GGIDAuthFlowView(controller:strings:)`. `strings.message(for: error)` maps
`GGIDError` to a banner with the retry countdown for lockouts and rate limits.

## Components for your own screens

`GGIDButton` (`.primary`, `.tonal`, `.quiet`, `.destructive`; loading state),
`GGIDSignInOptions`, `GGIDProviderIcon` / `GGIDPasskeyIcon`,
`GGIDThemePicker` and `GGIDAuthMessage` (banner model with `.info` /
`.success` / `.error` styles) are public. The cards, fields and hero pane of
the flow are internal to `GGIDAuthFlowView`; reuse them by embedding that view
rather than by copying.

## Demo: VirtualCourt

```sh
cd sdk/swift-ui && swift run VirtualCourtDemo        # macOS
```

"Demo" mode replays a scripted deployment (`DemoServer.swift`) so every
screen, theme, appearance and language can be tried without a server. "Live"
mode is enabled when the `GGID_E2E_*` variables of the core README are set.
The toolbar switches theme, appearance, language (EN / 中文) and mode.

## Tests

```sh
swift test        # 27 tests: controller flows, options model, strings, themes, layout
```
