import Accelerate
import AppKit
import SwiftUI
import Testing
@testable import Salvo

/// Renders views to PNG files in app/Snapshots, so that a person (or an
/// agent) can look at every main state of the UI without running the app.
///
/// A view is put into a window that is never shown, laid out, and its bitmap
/// is written to disk. The data is a recording of the seeded demo cloud in
/// Tests/SnapshotData, and the clock is fixed to the time of the recording,
/// so the pictures only change when the UI changes.
///
/// Materials and Liquid Glass need the window server, so they do not draw
/// here. The snapshots of the panel use a flat ground in their place; the
/// files named `live-*` are captures of the running app with the real glass.
@MainActor
enum Snapshot {
    static let folder: URL = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("Snapshots")
    static let dataFolder: URL = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().appendingPathComponent("SnapshotData")

    /// The time of the recording. Clocks and countdowns show this moment.
    static let now: Date = {
        let text = (try? String(contentsOf: dataFolder.appendingPathComponent("recorded-at.txt"), encoding: .utf8)) ?? ""
        return SalvoJSON.parseDate(text.trimmingCharacters(in: .whitespacesAndNewlines)) ?? Date(timeIntervalSince1970: 1_797_384_000)
    }()

    static func text(_ name: String) throws -> String {
        try String(contentsOf: dataFolder.appendingPathComponent(name), encoding: .utf8)
    }

    static func result<R: Decodable & Sendable>(_ name: String, as type: R.Type = R.self) throws -> R {
        let line = Data(try text(name).utf8)
        guard case .result(let value) = try CLILineDecoder.decode(line, as: R.self) else {
            throw CLIError(message: "\(name) holds no result.")
        }
        return value
    }

    /// An app model on the recorded demo data. Every command that a view
    /// runs when it appears gets the recorded answer.
    static func app(edit: (Store) throws -> Void = { _ in }) throws -> AppModel {
        let transport = ScriptedTransport()
        transport.on(["ls"], .text(try text("ls.json")))
        transport.on(["cost"], .text(try text("cost.json")))
        transport.on(["sizes"], .text(try text("sizes.json")))
        transport.on(["catalog"], .text(try text("catalog.json")))
        let doctor = try text("doctor.json")
        let doctorFix = try text("doctor-fix.json")
        transport.on(["doctor"]) { command in
            .text(command.arguments.contains("--fix") ? doctorFix : doctor)
        }
        transport.on(["provider", "ls"], .text(try text("provider-ls.json")))
        transport.on(["provider", "locations"], .text(try text("locations.json")))
        transport.on(["config"], .text(try text("config.json")))
        transport.on(["status"], .text(try text("status-dev.json")))

        let store = Store(cli: SalvoCLI(transport: transport))
        store.now = { now }
        let list: MachineList = try result("ls.json")
        let sizes: SizesResult = try result("sizes.json")
        let accounts: ProviderList = try result("provider-ls.json")
        let config: ConfigResult = try result("config.json")
        store.seed(
            machines: list.machines ?? [],
            catalog: try result("catalog.json"),
            cost: try result("cost.json"),
            accounts: accounts.providers ?? [],
            settings: config.settings,
            doctor: try result("doctor.json"),
            sizes: [
                Store.sizesKey(provider: "demo", location: "demo1"): sizes,
                Store.sizesKey(provider: "demo", location: "demo1", arch: "amd64"): sizes,
            ]
        )
        try edit(store)
        // Each app has choices of its own: several snapshots are made at once.
        made += 1
        let suite = "app.salvo.Salvo.snapshots.\(made)"
        let defaults = UserDefaults(suiteName: suite) ?? .standard
        defaults.removePersistentDomain(forName: suite)
        return AppModel(store: store, preferences: Preferences(defaults: defaults), isDemo: true, cliURL: nil)
    }

    /// Keeps 32 levels per color channel and drops the transparency. The
    /// picture looks the same to the eye and its PNG is much smaller.
    private static func compact(_ bitmap: NSBitmapImageRep) -> NSBitmapImageRep {
        guard let source = bitmap.bitmapData, bitmap.samplesPerPixel == 4, bitmap.bitsPerSample == 8,
              let result = NSBitmapImageRep(
                  bitmapDataPlanes: nil,
                  pixelsWide: bitmap.pixelsWide,
                  pixelsHigh: bitmap.pixelsHigh,
                  bitsPerSample: 8,
                  samplesPerPixel: 3,
                  hasAlpha: false,
                  isPlanar: false,
                  colorSpaceName: .deviceRGB,
                  bytesPerRow: bitmap.pixelsWide * 3,
                  bitsPerPixel: 24
              ),
              let target = result.bitmapData else { return bitmap }
        // vImage and not a loop: the tests run without the optimizer, and a
        // loop over every pixel took longer there than all of the drawing.
        let levels: [UInt8] = (0...255).map { value in
            UInt8((Double((Double(value) / 255 * 31).rounded()) * 255 / 31).rounded())
        }
        var from = vImage_Buffer(data: source, height: vImagePixelCount(bitmap.pixelsHigh), width: vImagePixelCount(bitmap.pixelsWide), rowBytes: bitmap.bytesPerRow)
        var to = vImage_Buffer(data: target, height: from.height, width: from.width, rowBytes: result.bytesPerRow)
        guard vImageConvert_RGBA8888toRGB888(&from, &to, vImage_Flags(kvImageNoFlags)) == kvImageNoError else { return bitmap }
        // The three channels of a row are one row of single bytes.
        var bytes = vImage_Buffer(data: target, height: from.height, width: from.width * 3, rowBytes: result.bytesPerRow)
        guard vImageTableLookUp_Planar8(&bytes, &bytes, levels, vImage_Flags(kvImageNoFlags)) == kvImageNoError else { return bitmap }
        result.size = bitmap.size
        return result
    }

    private static var made = 0

    /// Pixels per point. 1 for the folder; the site needs its two pictures at
    /// 2, see docs/notes/site.md.
    private static let scale = CGFloat(Double(ProcessInfo.processInfo.environment["SNAPSHOT_SCALE"] ?? "") ?? 1)

    /// How many views wait for their picture at the same time. Most of the
    /// time of a snapshot is the pause in which a view settles.
    private static let turns = Turns(4)

    @MainActor
    private final class Turns {
        private var free: Int
        private var waiting: [CheckedContinuation<Void, Never>] = []

        init(_ count: Int) { free = count }

        func take() async {
            if free > 0 {
                free -= 1
            } else {
                await withCheckedContinuation { waiting.append($0) }
            }
        }

        func give() {
            if waiting.isEmpty { free += 1 } else { waiting.removeFirst().resume() }
        }
    }

    enum Ground {
        /// The window's own background.
        case window
        /// A desktop picture stand-in, with the view on a flat panel: for the menu bar panel.
        case panel
    }

    enum Appearance {
        case light, dark
    }

    /// Renders `content` into `<name>-light.png` and `<name>-dark.png`. The
    /// main states get both; `only` gives a state of the second row one
    /// picture, to keep the folder small.
    /// A height of 0 takes the height that the content wants.
    static func render(
        _ name: String,
        width: CGFloat,
        height: CGFloat = 0,
        ground: Ground = .window,
        app: AppModel,
        only: Appearance? = nil,
        settle: Duration = .milliseconds(450),
        @ViewBuilder content: () -> some View
    ) async throws {
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        await turns.take()
        defer { turns.give() }
        let view = content()
        // Light and dark wait side by side, so that the pause counts once.
        var stages: [(dark: Bool, window: NSWindow, hosting: NSHostingView<AnyView>)] = []
        for dark in [false, true] where only == nil || (only == .dark) == dark {
            let root = SnapshotRoot(ground: ground, width: width, height: height) { view }
                .environment(app)
                .environment(\.fixedNow, now)
                .environment(\.colorScheme, dark ? .dark : .light)
            let hosting = NSHostingView(rootView: AnyView(root))
            let appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
            hosting.appearance = appearance
            let window = NSWindow(
                contentRect: NSRect(x: -30000, y: -30000, width: width, height: max(height, 400)),
                styleMask: [.borderless],
                backing: .buffered,
                defer: false
            )
            window.isReleasedWhenClosed = false
            window.appearance = appearance
            window.contentView = hosting
            // Let the views appear and their tasks run, then size and draw.
            hosting.layoutSubtreeIfNeeded()
            stages.append((dark, window, hosting))
        }
        try await Task.sleep(for: .milliseconds(120))
        for (_, window, hosting) in stages {
            let fitting = hosting.fittingSize
            let size = NSSize(width: ground == .panel ? width + 68 : width, height: height > 0 ? height : fitting.height)
            window.setContentSize(size)
            hosting.frame = NSRect(origin: .zero, size: size)
            hosting.layoutSubtreeIfNeeded()
        }
        try await Task.sleep(for: settle)
        for (dark, window, hosting) in stages {
            hosting.layoutSubtreeIfNeeded()

            // One pixel per point keeps the folder small, and is enough to
            // judge layout, text and color. The `live-*` captures are sharp.
            guard let bitmap = NSBitmapImageRep(
                bitmapDataPlanes: nil,
                pixelsWide: Int((hosting.bounds.width * scale).rounded()),
                pixelsHigh: Int((hosting.bounds.height * scale).rounded()),
                bitsPerSample: 8,
                samplesPerPixel: 4,
                hasAlpha: true,
                isPlanar: false,
                colorSpaceName: .deviceRGB,
                bytesPerRow: 0,
                bitsPerPixel: 0
            ) else {
                throw CLIError(message: "No bitmap for \(name).")
            }
            bitmap.size = hosting.bounds.size
            hosting.cacheDisplay(in: hosting.bounds, to: bitmap)
            guard let png = compact(bitmap).representation(using: .png, properties: [:]) else {
                throw CLIError(message: "No PNG for \(name).")
            }
            let file = folder.appendingPathComponent("\(name)-\(dark ? "dark" : "light").png")
            try png.write(to: file, options: .atomic)
            window.contentView = nil
            window.close()
            #expect(bitmap.pixelsWide > 100 && bitmap.pixelsHigh > 100, "\(name) is empty.")
        }
    }
}

private struct SnapshotRoot<Content: View>: View {
    var ground: Snapshot.Ground
    var width: CGFloat
    var height: CGFloat
    @ViewBuilder var content: Content
    @Environment(\.colorScheme) private var scheme

    var body: some View {
        switch ground {
        case .window:
            content
                .frame(width: width)
                .frame(height: height > 0 ? height : nil, alignment: .top)
                .fixedSize(horizontal: false, vertical: height == 0)
                .background(Color(nsColor: .windowBackgroundColor))
        case .panel:
            content
                .frame(width: width)
                .fixedSize(horizontal: false, vertical: true)
                .background(
                    RoundedRectangle(cornerRadius: Metrics.panelCorner, style: .continuous)
                        .fill(scheme == .dark ? Color(red: 0.13, green: 0.13, blue: 0.16).opacity(0.96) : Color(red: 0.97, green: 0.97, blue: 0.98).opacity(0.96))
                )
                .overlay(
                    RoundedRectangle(cornerRadius: Metrics.panelCorner, style: .continuous)
                        .strokeBorder(Color.primary.opacity(scheme == .dark ? 0.16 : 0.1), lineWidth: 0.5)
                )
                .clipShape(RoundedRectangle(cornerRadius: Metrics.panelCorner, style: .continuous))
                .shadow(color: .black.opacity(scheme == .dark ? 0.45 : 0.18), radius: 14, y: 6)
                .padding(.horizontal, 34)
                .padding(.top, 20)
                .padding(.bottom, 44)
                // A flat stand-in for the desktop behind the panel. A flat
                // color keeps the files small.
                .background(scheme == .dark ? Color(red: 0.13, green: 0.12, blue: 0.24) : Color(red: 0.84, green: 0.85, blue: 0.96))
        }
    }
}
