import AppKit
import SwiftUI

// Salvo's mark draws the product's model: a machine has a volume that stays
// (the bar) and a server that exists only while it works (the block above
// it). Off, the block is an outline. Running, it is solid. While the machine
// starts, the block fills as the steps finish.
//
// The menu bar glyph, the mark in every row and the app icon share this
// geometry.

enum GlyphGeometry {
    /// All values are shares of the glyph's side.
    static let inset: CGFloat = 0.11
    static let barHeight: CGFloat = 0.125
    static let barBottom: CGFloat = 0.10
    static let gap: CGFloat = 0.10
    static let blockTop: CGFloat = 0.13
    static let blockCorner: CGFloat = 0.15
    static let stroke: CGFloat = 0.085

    /// The bar, in a square of `side` with the origin at the top left.
    static func bar(side: CGFloat) -> CGRect {
        CGRect(
            x: side * inset,
            y: side * (1 - barBottom - barHeight),
            width: side * (1 - 2 * inset),
            height: side * barHeight
        )
    }

    static func block(side: CGFloat) -> CGRect {
        let bar = bar(side: side)
        let top = side * blockTop
        return CGRect(x: bar.minX, y: top, width: bar.width, height: bar.minY - side * gap - top)
    }
}

enum GlyphFill: Equatable {
    /// No server: an outline with gaps.
    case absent
    /// A server: solid.
    case present
    /// On the way: an outline that is filled up to this share, from 0 to 1.
    case partial(Double)
    /// Needs attention: solid, with an exclamation mark cut out.
    case alert
}

/// The mark of one machine, in its state color.
struct MachineMark: View {
    var state: MachineState
    /// The share of the start or stop that is done, when one runs.
    var progress: Double?
    var size: CGFloat = 16
    /// The icon that the user gave this machine: the name of a system
    /// symbol. It stands in the place of the block and follows the same
    /// states. Nil is Salvo's own block.
    var icon: String?

    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.fixedNow) private var fixedNow
    @State private var breathing = false

    private var fill: GlyphFill {
        switch state {
        case .running: return .present
        case .starting: return .partial(progress ?? 0.35)
        case .stopping: return .partial(1 - (progress ?? 0.5))
        case .unreachable, .error: return .alert
        default: return .absent
        }
    }

    var body: some View {
        Group {
            if let icon {
                IconMark(symbol: icon, state: state, fill: fill, size: size, breathing: breathing)
            } else {
                block
            }
        }
        .compositingGroup()
        .frame(width: size, height: size)
        .animation(.salvo, value: progress)
        .onAppear { updateBreathing() }
        .onChange(of: state) { updateBreathing() }
        .accessibilityElement()
        .accessibilityLabel(state.word)
    }

    private var block: some View {
        Canvas { context, canvas in
            let side = min(canvas.width, canvas.height)
            let color = state.color
            let bar = GlyphGeometry.bar(side: side)
            let block = GlyphGeometry.block(side: side)
            let corner = side * GlyphGeometry.blockCorner
            let blockPath = Path(roundedRect: block, cornerRadius: corner, style: .continuous)

            // The volume stays, whatever the server does.
            let barColor: Color = state == .off || !state.isKnown ? .stateOff.opacity(0.75) : color.opacity(0.55)
            context.fill(Path(roundedRect: bar, cornerRadius: bar.height / 2), with: .color(barColor))

            switch fill {
            case .absent:
                let line = max(1, side * GlyphGeometry.stroke)
                let inner = block.insetBy(dx: line / 2, dy: line / 2)
                context.stroke(
                    Path(roundedRect: inner, cornerRadius: corner - line / 2, style: .continuous),
                    with: .color(.stateOff),
                    style: StrokeStyle(lineWidth: line, lineCap: .round, dash: [side * 0.14, side * 0.13])
                )
            case .present:
                context.fill(blockPath, with: .color(color))
            case .partial(let share):
                let line = max(1, side * GlyphGeometry.stroke)
                let inner = block.insetBy(dx: line / 2, dy: line / 2)
                context.stroke(
                    Path(roundedRect: inner, cornerRadius: corner - line / 2, style: .continuous),
                    with: .color(color.opacity(0.55)),
                    lineWidth: line
                )
                let level = max(0.12, min(1, share))
                var filled = context
                filled.clip(to: blockPath)
                let rect = CGRect(x: block.minX, y: block.maxY - block.height * level, width: block.width, height: block.height * level)
                filled.fill(Path(rect), with: .color(color.opacity(breathing ? 0.62 : 1)))
            case .alert:
                context.fill(blockPath, with: .color(color))
                context.blendMode = .destinationOut
                let stem = CGRect(x: block.midX - side * 0.045, y: block.minY + block.height * 0.17, width: side * 0.09, height: block.height * 0.40)
                context.fill(Path(roundedRect: stem, cornerRadius: side * 0.04), with: .color(.black))
                let dot = CGRect(x: block.midX - side * 0.05, y: block.maxY - block.height * 0.31, width: side * 0.10, height: side * 0.10)
                context.fill(Path(ellipseIn: dot), with: .color(.black))
            }
        }
    }

    private func updateBreathing() {
        let moves = state.isChanging && !reduceMotion && fixedNow == nil
        if moves {
            withAnimation(.easeInOut(duration: 0.95).repeatForever(autoreverses: true)) { breathing = true }
        } else {
            withAnimation(.default) { breathing = false }
        }
    }
}

/// The mark of a machine with an icon of its own. The icon stands over the
/// same bar, and it tells the state the way the block does: an outline when
/// the machine is off, solid when it runs, filling up while it starts.
private struct IconMark: View {
    var symbol: String
    var state: MachineState
    var fill: GlyphFill
    var size: CGFloat
    var breathing: Bool

    var body: some View {
        let bar = GlyphGeometry.bar(side: size)
        let top = size * 0.03
        let height = bar.minY - size * GlyphGeometry.gap - top
        let color = state.color
        let barColor: Color = state == .off || !state.isKnown ? .stateOff.opacity(0.75) : color.opacity(0.55)
        ZStack(alignment: .topLeading) {
            Capsule()
                .fill(barColor)
                .frame(width: bar.width, height: bar.height)
                .offset(x: bar.minX, y: bar.minY)
            picture(color: color, height: height)
                .frame(width: bar.width, height: height)
                .offset(x: bar.minX, y: top)
        }
        .frame(width: size, height: size, alignment: .topLeading)
    }

    @ViewBuilder
    private func picture(color: Color, height: CGFloat) -> some View {
        switch fill {
        case .absent:
            glyph(filled: false, color: .stateOff)
        case .present:
            glyph(filled: true, color: color)
        case .partial(let share):
            let level = max(0.12, min(1, share))
            ZStack {
                glyph(filled: false, color: color.opacity(0.55))
                glyph(filled: true, color: color.opacity(breathing ? 0.62 : 1))
                    .mask(alignment: .bottom) {
                        Rectangle().frame(height: height * level)
                    }
            }
        case .alert:
            // Needs attention: the icon with a corner cut out, and an
            // exclamation mark in the hole.
            let badge = max(6, size * 0.44)
            let shift = CGSize(width: badge * 0.3, height: -badge * 0.12)
            glyph(filled: true, color: color)
                .mask {
                    CornerHole(diameter: badge, shift: shift)
                        .fill(style: FillStyle(eoFill: true))
                }
                .overlay(alignment: .topTrailing) {
                    Image(systemName: "exclamationmark")
                        .font(.system(size: badge * 0.74, weight: .heavy))
                        .foregroundStyle(color)
                        .frame(width: badge, height: badge)
                        .offset(shift)
                }
        }
    }

    /// The symbol gives the shape and the color fills it. A symbol that is
    /// colored and then masked can lose its color.
    private func glyph(filled: Bool, color: Color) -> some View {
        color.mask {
            Image(systemName: symbol)
                .resizable()
                .symbolRenderingMode(.monochrome)
                .symbolVariant(filled ? .fill : .none)
                .fontWeight(.semibold)
                .aspectRatio(contentMode: .fit)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }
}

/// Everything but a round hole at the top right corner.
private struct CornerHole: Shape {
    var diameter: CGFloat
    var shift: CGSize

    func path(in rect: CGRect) -> Path {
        var path = Path(rect.insetBy(dx: -diameter, dy: -diameter))
        path.addEllipse(in: CGRect(
            x: rect.maxX - diameter + shift.width,
            y: rect.minY + shift.height,
            width: diameter,
            height: diameter
        ))
        return path
    }
}

/// The menu bar glyph: the same mark as a template image, so that the system
/// colors it for a light or a dark menu bar.
enum MenuBarGlyph {
    static let size = NSSize(width: 18, height: 18)

    /// `opacity` dims the fill of a partial block. The animation uses it.
    static func image(_ fill: GlyphFill, opacity: CGFloat = 1) -> NSImage {
        let image = NSImage(size: size, flipped: true) { rect in
            draw(fill, in: rect, opacity: opacity)
            return true
        }
        image.isTemplate = true
        return image
    }

    static func draw(_ fill: GlyphFill, in rect: CGRect, opacity: CGFloat = 1) {
        guard let context = NSGraphicsContext.current?.cgContext else { return }
        let side = min(rect.width, rect.height)
        context.saveGState()
        context.translateBy(x: rect.minX + (rect.width - side) / 2, y: rect.minY + (rect.height - side) / 2)

        // In the menu bar the glyph is 18 points. Whole pixels keep it sharp.
        let bar = GlyphGeometry.bar(side: side).integralIfSmall(side)
        var block = GlyphGeometry.block(side: side).integralIfSmall(side)
        block.size.height = bar.minY - max(1.5, side * GlyphGeometry.gap) - block.minY
        let corner = side * GlyphGeometry.blockCorner
        let line = max(1.25, side * GlyphGeometry.stroke)
        let ink = NSColor.black

        ink.setFill()
        NSBezierPath(roundedRect: bar, xRadius: bar.height / 2, yRadius: bar.height / 2).fill()

        let blockPath = NSBezierPath(roundedRect: block, xRadius: corner, yRadius: corner)
        let outline = NSBezierPath(
            roundedRect: block.insetBy(dx: line / 2, dy: line / 2),
            xRadius: corner - line / 2,
            yRadius: corner - line / 2
        )
        outline.lineWidth = line

        switch fill {
        case .absent:
            ink.withAlphaComponent(0.9).setStroke()
            outline.lineCapStyle = .round
            outline.setLineDash([side * 0.13, side * 0.14], count: 2, phase: side * 0.02)
            outline.stroke()
        case .present:
            blockPath.fill()
        case .partial(let share):
            ink.withAlphaComponent(0.75).setStroke()
            outline.stroke()
            let level = max(0.15, min(1, share))
            context.saveGState()
            blockPath.addClip()
            ink.withAlphaComponent(opacity).setFill()
            NSBezierPath(rect: CGRect(x: block.minX, y: block.maxY - block.height * level, width: block.width, height: block.height * level)).fill()
            context.restoreGState()
        case .alert:
            blockPath.fill()
            context.setBlendMode(.destinationOut)
            let stem = CGRect(x: block.midX - side * 0.05, y: block.minY + block.height * 0.16, width: side * 0.10, height: block.height * 0.40)
            NSBezierPath(roundedRect: stem, xRadius: side * 0.04, yRadius: side * 0.04).fill()
            let dotSide = side * 0.11
            NSBezierPath(ovalIn: CGRect(x: block.midX - dotSide / 2, y: block.maxY - block.height * 0.16 - dotSide, width: dotSide, height: dotSide)).fill()
            context.setBlendMode(.normal)
        }
        context.restoreGState()
    }
}

private extension CGRect {
    func integralIfSmall(_ side: CGFloat) -> CGRect {
        guard side <= 32 else { return self }
        return CGRect(x: (minX * 2).rounded() / 2, y: (minY * 2).rounded() / 2, width: (width * 2).rounded() / 2, height: (height * 2).rounded() / 2)
    }
}
