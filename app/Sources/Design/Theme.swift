import AppKit
import SwiftUI

// The look of Salvo in one place: colors, type, spacing, corners, motion.
//
// A page is a cool, quiet ground. What belongs together lies on one white
// sheet (a dark gray one in the dark) with a hairline around it. One accent,
// indigo, marks the one thing to do and the current choice. State has its own
// four colors and nothing else uses them: green runs, amber changes, red needs
// you, gray is off.

extension Color {
    fileprivate static func adaptive(light: UInt32, dark: UInt32, lightAlpha: CGFloat = 1, darkAlpha: CGFloat = 1) -> Color {
        Color(nsColor: NSColor(name: nil) { appearance in
            let isDark = appearance.bestMatch(from: [.darkAqua, .vibrantDark, .accessibilityHighContrastDarkAqua, .accessibilityHighContrastVibrantDark, .aqua, .vibrantLight])
                .map { [.darkAqua, .vibrantDark, .accessibilityHighContrastDarkAqua, .accessibilityHighContrastVibrantDark].contains($0) } ?? false
            return isDark ? NSColor(hex: dark, alpha: darkAlpha) : NSColor(hex: light, alpha: lightAlpha)
        })
    }

    // MARK: Ground

    /// The ground of a window.
    static let canvas = adaptive(light: 0xF6F6F9, dark: 0x16161A)
    /// The ground of a dialog over a window. In the dark it is one step up, or
    /// its edge would be lost on the dimmed window.
    static let dialog = adaptive(light: 0xF6F6F9, dark: 0x1D1D22)
    /// The sheet that holds content on the ground.
    static let surface = adaptive(light: 0xFFFFFF, dark: 0x202025)
    /// A control that lies on a sheet or on the ground: a field, a quiet
    /// button, the track of a choice. A veil, so it is one step on any ground.
    static let control = adaptive(light: 0x1B1B2A, dark: 0xF0F0FF, lightAlpha: 0.06, darkAlpha: 0.085)
    /// Where the user types.
    static let field = adaptive(light: 0xFFFFFF, dark: 0x111114)
    static let fieldLine = adaptive(light: 0x14143C, dark: 0xF0F0FF, lightAlpha: 0.17, darkAlpha: 0.16)
    /// The part of a control that is on, over `control`.
    static let raised = adaptive(light: 0xFFFFFF, dark: 0x4A4A55)
    /// A quiet button at rest, under the pointer and pressed.
    static func quietFill(_ level: Int) -> Color {
        [adaptive(light: 0x1B1B2A, dark: 0xF0F0FF, lightAlpha: 0.075, darkAlpha: 0.13),
         adaptive(light: 0x1B1B2A, dark: 0xF0F0FF, lightAlpha: 0.12, darkAlpha: 0.19),
         adaptive(light: 0x1B1B2A, dark: 0xF0F0FF, lightAlpha: 0.17, darkAlpha: 0.25)][level]
    }
    static let hoverFill = adaptive(light: 0x14143C, dark: 0xF0F0FF, lightAlpha: 0.05, darkAlpha: 0.07)
    static let hairline = adaptive(light: 0x14143C, dark: 0xF0F0FF, lightAlpha: 0.09, darkAlpha: 0.10)

    // MARK: Text

    static let ink = adaptive(light: 0x1B1B22, dark: 0xF2F2F6)
    static let inkSecondary = adaptive(light: 0x63636F, dark: 0xA9A9B6)
    static let inkTertiary = adaptive(light: 0x858592, dark: 0x82828F)

    // MARK: Accent

    /// Indigo for text, lines and marks: #4f46e5 on light, #a5b4fc on dark. The same as the CLI.
    static let salvoAccent = adaptive(light: 0x4F46E5, dark: 0xA5B4FC)
    /// Indigo as the ground of the primary button. White text reads on both.
    static let accentFill = adaptive(light: 0x4F46E5, dark: 0x5F5AF0)
    static let accentSoft = adaptive(light: 0x4F46E5, dark: 0xA5B4FC, lightAlpha: 0.09, darkAlpha: 0.15)
    static let onAccent = Color.white

    // MARK: State

    static let stateRunning = adaptive(light: 0x16A34A, dark: 0x4ADE80)
    static let stateChanging = adaptive(light: 0xD97706, dark: 0xFBBF24)
    static let stateProblem = adaptive(light: 0xDC2626, dark: 0xF87171)
    static let stateOff = adaptive(light: 0x8E8E9A, dark: 0x90909C)

    /// The state colors as text need more contrast on a light ground.
    static let textRunning = adaptive(light: 0x15803D, dark: 0x4ADE80)
    static let textChanging = adaptive(light: 0xB45309, dark: 0xFBBF24)
    static let textProblem = adaptive(light: 0xB91C1C, dark: 0xFCA5A5)
}

extension NSColor {
    convenience init(hex: UInt32, alpha: CGFloat = 1) {
        self.init(
            srgbRed: CGFloat((hex >> 16) & 0xFF) / 255,
            green: CGFloat((hex >> 8) & 0xFF) / 255,
            blue: CGFloat(hex & 0xFF) / 255,
            alpha: alpha
        )
    }
}

extension MachineState {
    var color: Color {
        switch self {
        case .running: return .stateRunning
        case .starting, .stopping: return .stateChanging
        case .unreachable, .error: return .stateProblem
        default: return .stateOff
        }
    }

    var textColor: Color {
        switch self {
        case .running: return .textRunning
        case .starting, .stopping: return .textChanging
        case .unreachable, .error: return .textProblem
        default: return .inkSecondary
        }
    }

    /// One word for VoiceOver and for places without room for the summary.
    var word: String {
        switch self {
        case .off: return "Off"
        case .starting: return "Starting"
        case .running: return "Running"
        case .stopping: return "Stopping"
        case .unreachable: return "Unreachable"
        case .error: return "Error"
        default: return rawValue.isEmpty ? "Unknown" : rawValue.capitalized
        }
    }
}

/// Distances. Use these; a number of its own is a sign that something is off.
enum Space {
    static let xs: CGFloat = 4
    static let s: CGFloat = 8
    static let m: CGFloat = 12
    static let l: CGFloat = 16
    static let xl: CGFloat = 24
    static let xxl: CGFloat = 32
}

enum Metrics {
    static let panelWidth: CGFloat = 360
    static let panelCorner: CGFloat = 18
    /// The corner of a sheet of content.
    static let cardCorner: CGFloat = 12
    /// A row that lights up, a notice.
    static let rowCorner: CGFloat = 10
    /// A field, a choice, a small button.
    static let controlCorner: CGFloat = 8
    /// The readable width of a page.
    static let contentWidth: CGFloat = 660
}

/// The type scale. Six sizes and one face for code.
extension Font {
    /// The one sentence of a setup screen.
    static let hero = Font.system(size: 28, weight: .bold)
    /// The name at the top of a page.
    static let pageTitle = Font.system(size: 24, weight: .bold)
    /// A number that leads: a cost, a time.
    static let figure = Font.system(size: 20, weight: .semibold)
    /// The title of a sheet that opens over the window.
    static let sheetTitle = Font.system(size: 17, weight: .semibold)
    /// The name of a row, the title of a section.
    static let strong = Font.system(size: 13, weight: .medium)
    static let content = Font.system(size: 13)
    static let small = Font.system(size: 12)
    static let caption = Font.system(size: 11)
    /// For commands, host names and codes.
    static let code = Font.system(size: 12, design: .monospaced)
}

extension Animation {
    /// Fast and settled. State changes use this.
    static let salvo = Animation.smooth(duration: 0.28)
    /// A hover, a press, a choice.
    static let quick = Animation.easeOut(duration: 0.12)
}

extension View {
    /// The ground of a window or a sheet, and the ink on it.
    func salvoGround(_ ground: Color = .canvas) -> some View {
        foregroundStyle(Color.ink)
            .tint(Color.accentFill)
            .background(ground.ignoresSafeArea())
    }
}

// MARK: - Time

private struct FixedNowKey: EnvironmentKey {
    static let defaultValue: Date? = nil
}

extension EnvironmentValues {
    /// Set for snapshots, so that clocks and countdowns show the same text
    /// every time. Nil in the running app.
    var fixedNow: Date? {
        get { self[FixedNowKey.self] }
        set { self[FixedNowKey.self] = newValue }
    }
}

/// Gives its content the current time and draws it again every `every` seconds.
struct Ticking<Content: View>: View {
    var every: TimeInterval
    @ViewBuilder var content: (Date) -> Content
    @Environment(\.fixedNow) private var fixedNow

    init(every: TimeInterval = 1, @ViewBuilder content: @escaping (Date) -> Content) {
        self.every = every
        self.content = content
    }

    var body: some View {
        if let fixedNow {
            content(fixedNow)
        } else {
            TimelineView(.periodic(from: .now, by: every)) { context in
                content(context.date)
            }
        }
    }
}

// MARK: - Glass

extension View {
    /// The panel's ground: Liquid Glass on macOS 26, the popover material before.
    @ViewBuilder
    func panelGround(cornerRadius: CGFloat) -> some View {
        if #available(macOS 26, *) {
            self.glassEffect(.regular, in: RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
        } else {
            self.background(
                VisualEffect(material: .popover, blending: .behindWindow)
                    .clipShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
            )
            .overlay(
                RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)
                    .strokeBorder(Color.primary.opacity(0.12), lineWidth: 0.5)
            )
        }
    }
}

struct VisualEffect: NSViewRepresentable {
    var material: NSVisualEffectView.Material
    var blending: NSVisualEffectView.BlendingMode

    func makeNSView(context: Context) -> NSVisualEffectView {
        let view = NSVisualEffectView()
        view.state = .active
        return view
    }

    func updateNSView(_ view: NSVisualEffectView, context: Context) {
        view.material = material
        view.blendingMode = blending
    }
}
