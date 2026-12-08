import SwiftUI
import GGIDClient
import GGIDClientUI
import GGIDTheme

// VirtualCourt demo of the GGID UI kit (macOS: `swift run VirtualCourtDemo`).
//
// "Demo" mode replays a scripted deployment so every screen and every theme
// can be tried offline; "Live" mode talks to the deployment described by the
// GGID_E2E_* variables (see README). The toolbar switches theme, appearance,
// language and mode.

@main
@MainActor
struct VirtualCourtDemoApp: App {
    enum Mode: String, CaseIterable, Identifiable {
        case demo, live
        var id: String { rawValue }
        var title: String { self == .demo ? "Demo" : "Live" }
    }

    enum Language: String, CaseIterable, Identifiable {
        case english = "EN"
        case chinese = "中文"
        var id: String { rawValue }
        var strings: GGIDAuthStrings { self == .english ? .english : .zhHans }
    }

    @State private var themes = GGIDThemeController()
    @State private var mode: Mode
    @State private var language: Language = .english
    @State private var controller: GGIDAuthController
    @State private var status = ""

    init() {
        let live = LiveDeployment.client() != nil
        _mode = State(initialValue: live ? .live : .demo)
        _controller = State(initialValue: Self.makeController(mode: live ? .live : .demo))
    }

    var body: some Scene {
        WindowGroup("VirtualCourt · GGID") {
            GGIDAuthFlowView(controller: controller, strings: language.strings)
                .ggidTheme(themes.theme)
                .ggidReadsAppearance()
                .task { await controller.appear() }
                .toolbar {
                    ToolbarItemGroup(placement: .automatic) {
                        Picker("Mode", selection: $mode) {
                            ForEach(Mode.allCases) { Text($0.title).tag($0) }
                        }
                        .pickerStyle(.segmented)
                        .frame(width: 140)
                        .onChange(of: mode) { _, newMode in
                            controller = Self.makeController(mode: newMode)
                            Task { await controller.appear() }
                        }
                        Picker("Language", selection: $language) {
                            ForEach(Language.allCases) { Text($0.rawValue).tag($0) }
                        }
                        .frame(width: 110)
                        GGIDThemePicker(themes)
                    }
                }
                .onChange(of: language) { _, newLanguage in
                    controller.strings = newLanguage.strings
                }
        }
        .defaultSize(width: 1180, height: 780)
        .commands {
            CommandGroup(after: .newItem) {
                Button("Sign out") {
                    Task {
                        await controller.signOut()
                    }
                }
                .disabled(!controller.isSignedIn)
            }
        }
    }

    private static func makeController(mode: Mode) -> GGIDAuthController {
        let options = GGIDSignInOptionsModel(passkeyEnabled: mode == .demo)
        if mode == .live, let client = LiveDeployment.client() {
            let controller = GGIDAuthController(client: client, options: options)
            controller.onPasskey = nil
            return controller
        }
        let controller = GGIDAuthController(client: DemoServer.client(), options: options)
        controller.webAuthenticationSession = DemoWebAuthenticationSession()
        controller.onPasskey = {
            // A real app runs ASAuthorization here; the demo only shows the tile.
        }
        return controller
    }
}
