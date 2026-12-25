import Foundation

/// How this run of the app was started.
enum AppEnvironment {
    /// The demo cloud: free, on this computer. Every `salvo` process that the
    /// app starts then gets `SALVO_DEMO=1`.
    static let isDemo: Bool = {
        CommandLine.arguments.contains("--demo") || ProcessInfo.processInfo.environment["SALVO_DEMO"] == "1"
    }()

    /// The unit tests load into the app. The app then starts nothing by itself.
    static let isTesting: Bool = {
        ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
            || ProcessInfo.processInfo.environment["XCTestBundlePath"] != nil
            || NSClassFromString("XCTestCase") != nil
    }()

    /// The demo keeps its own settings, so that trying Salvo does not change
    /// the settings of the real app.
    nonisolated(unsafe) static let defaults: UserDefaults = {
        if isTesting { return UserDefaults(suiteName: "app.salvo.Salvo.tests") ?? .standard }
        if isDemo { return UserDefaults(suiteName: "app.salvo.Salvo.demo") ?? .standard }
        return .standard
    }()

    static var supportFolder: URL {
        let base = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
            ?? URL(fileURLWithPath: NSHomeDirectory()).appendingPathComponent("Library/Application Support")
        return base.appendingPathComponent(isDemo ? "Salvo Demo" : "Salvo", isDirectory: true)
    }
}
