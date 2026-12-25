import AppKit
import SwiftUI

// MARK: - Text

extension Text {
    /// Text from the CLI. Words between backticks, such as `salvo bake`, show
    /// in a monospaced face. Nothing else in the text is interpreted.
    init(cli text: String, codeSize: CGFloat = 12) {
        var result = AttributedString()
        for (index, part) in text.components(separatedBy: "`").enumerated() where !part.isEmpty {
            var piece = AttributedString(part)
            if index % 2 == 1 {
                piece.font = .system(size: codeSize, weight: .medium, design: .monospaced)
            }
            result += piece
        }
        self.init(result)
    }
}

// MARK: - Notices

/// A message that needs the user, with its hint and the buttons that answer it.
struct Notice<Actions: View>: View {
    enum Kind {
        case error, warning, info, question

        var color: Color {
            switch self {
            case .error: return .stateProblem
            case .warning, .question: return .stateChanging
            case .info: return .salvoAccent
            }
        }

        var symbol: String {
            switch self {
            case .error: return "exclamationmark.octagon.fill"
            case .warning: return "exclamationmark.triangle.fill"
            case .info: return "info.circle.fill"
            case .question: return "questionmark.circle.fill"
            }
        }
    }

    var kind: Kind = .error
    var message: String
    var hint: String = ""
    var compact = false
    /// The buttons stand at the right end of the line, not under the text.
    var inline = false
    @ViewBuilder var actions: Actions

    var body: some View {
        HStack(alignment: inline ? .center : .firstTextBaseline, spacing: 9) {
            Image(systemName: kind.symbol)
                .font(.system(size: compact ? 12 : 14))
                .foregroundStyle(kind.color)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 8) {
                VStack(alignment: .leading, spacing: 2) {
                    Text(cli: message)
                        .font(.system(size: compact ? 12 : 13, weight: .medium))
                        .foregroundStyle(.primary)
                        .fixedSize(horizontal: false, vertical: true)
                    if !hint.isEmpty {
                        Text(cli: hint)
                            .font(.small)
                            .foregroundStyle(Color.inkSecondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .textSelection(.enabled)
                if !inline { actions }
            }
            Spacer(minLength: 0)
            if inline { actions }
        }
        .padding(.horizontal, compact ? 10 : 14)
        .padding(.vertical, compact ? 9 : 11)
        .background(ground, in: RoundedRectangle(cornerRadius: Metrics.rowCorner, style: .continuous))
        .overlay {
            if kind != .error, !compact {
                RoundedRectangle(cornerRadius: Metrics.rowCorner, style: .continuous).strokeBorder(Color.hairline, lineWidth: 1)
            }
        }
        .accessibilityElement(children: .contain)
    }

    /// Only an error colors its ground. For the others the sign is enough.
    private var ground: Color {
        kind == .error ? kind.color.opacity(0.10) : compact ? Color.primary.opacity(0.06) : Color.surface
    }
}

extension Notice where Actions == EmptyView {
    init(kind: Kind = .error, message: String, hint: String = "", compact: Bool = false) {
        self.init(kind: kind, message: message, hint: hint, compact: compact) { EmptyView() }
    }

    init(_ error: CLIError, compact: Bool = false) {
        self.init(kind: .error, message: error.message, hint: error.hint, compact: compact) { EmptyView() }
    }
}

// MARK: - Sheets of content

/// The sheet that holds what belongs together. Never one inside another.
struct Card<Content: View>: View {
    var padding: CGFloat = Space.l
    @ViewBuilder var content: Content

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: Metrics.cardCorner, style: .continuous)
        content
            .padding(padding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Color.surface, in: shape)
            .clipShape(shape)
            .overlay(shape.strokeBorder(Color.hairline, lineWidth: 1).allowsHitTesting(false))
    }
}

/// The thin line between two rows, or two columns.
struct Hairline: View {
    var vertical = false

    var body: some View {
        Rectangle()
            .fill(Color.hairline)
            .frame(width: vertical ? 1 : nil, height: vertical ? nil : 1)
            .accessibilityHidden(true)
    }
}

/// A card of rows, with a hairline between them. `inset` is where the line
/// begins: at the text of the rows.
struct CardList<Content: View>: View {
    var inset: CGFloat = Row<EmptyView, EmptyView>.padding
    @ViewBuilder var content: Content

    var body: some View {
        Card(padding: 0) {
            VStack(alignment: .leading, spacing: 0) {
                Group(subviews: content) { rows in
                    ForEach(rows) { row in
                        if row.id != rows.first?.id { Hairline().padding(.leading, inset) }
                        row
                    }
                }
            }
        }
    }
}

/// One line of a list: a mark, a name, one short line about it at most, and
/// one control or value at the right.
struct Row<Mark: View, Trailing: View>: View {
    static var padding: CGFloat { 14 }
    /// Where the text begins in a row that has a mark.
    static var textInset: CGFloat { 14 + 20 + 11 }

    var title: String
    var detail: String?
    var isMono = false
    /// The detail holds a path or a name to copy. It stays on one line.
    var selectable = false
    @ViewBuilder var mark: Mark
    @ViewBuilder var trailing: Trailing

    var body: some View {
        HStack(alignment: .center, spacing: 11) {
            if Mark.self != EmptyView.self {
                mark.frame(width: 20)
            }
            VStack(alignment: .leading, spacing: 2) {
                Text(cli: title, codeSize: 12.5)
                    .font(.strong)
                    .foregroundStyle(.primary)
                if let detail, !detail.isEmpty { about(detail) }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            trailing
        }
        .padding(.horizontal, Self.padding)
        .padding(.vertical, 8)
        .frame(minHeight: 44)
    }

    @ViewBuilder
    private func about(_ text: String) -> some View {
        let line = Text(cli: text, codeSize: 11.5)
            .font(isMono ? .system(size: 11.5, design: .monospaced) : .small)
            .foregroundStyle(Color.inkSecondary)
        if selectable {
            line.textSelection(.enabled).lineLimit(1).truncationMode(.middle).help(text.replacingOccurrences(of: "`", with: ""))
        } else {
            line.fixedSize(horizontal: false, vertical: true)
        }
    }
}

extension Row where Mark == EmptyView {
    init(_ title: String, detail: String? = nil, selectable: Bool = false, @ViewBuilder trailing: () -> Trailing) {
        self.init(title: title, detail: detail, selectable: selectable, mark: { EmptyView() }, trailing: trailing)
    }
}

extension Row where Mark == EmptyView, Trailing == EmptyView {
    init(_ title: String, detail: String? = nil, selectable: Bool = false) {
        self.init(title: title, detail: detail, selectable: selectable, mark: { EmptyView() }, trailing: { EmptyView() })
    }
}

/// A row that is a button as a whole. It lights up under the pointer.
struct RowButtonStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View { Face(configuration: configuration) }

    private struct Face: View {
        let configuration: Configuration
        @Environment(\.isEnabled) private var isEnabled
        @State private var hovering = false

        var body: some View {
            configuration.label
                .background(Color.primary.opacity(!isEnabled ? 0 : configuration.isPressed ? 0.08 : hovering ? 0.04 : 0))
                .contentShape(Rectangle())
                .onHover { hovering = $0 }
                .animation(.quick, value: hovering)
        }
    }
}

// MARK: - Pages

/// The frame of every page of the window: a scrolling column with a readable width.
struct DetailPage<Content: View>: View {
    @ViewBuilder var content: Content

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Space.xl) {
                content
            }
            .frame(maxWidth: Metrics.contentWidth, alignment: .leading)
            .padding(.horizontal, Space.xxl)
            .padding(.top, Space.s)
            .padding(.bottom, 40)
            .frame(maxWidth: .infinity)
        }
        .scrollBounceBehavior(.basedOnSize)
        .salvoGround()
        .toolbar(removing: .title)
        .toolbarBackgroundVisibility(.hidden, for: .windowToolbar)
    }
}

/// The name of a page, at most one line about it, and its one action.
struct PageHeader<Action: View>: View {
    var title: String
    var detail: String?
    @ViewBuilder var action: Action

    var body: some View {
        HStack(alignment: .center, spacing: Space.l) {
            VStack(alignment: .leading, spacing: 4) {
                Text(title)
                    .font(.pageTitle)
                    .accessibilityAddTraits(.isHeader)
                if let detail {
                    Text(detail)
                        .font(.content)
                        .foregroundStyle(Color.inkSecondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            Spacer(minLength: 0)
            action
        }
    }
}

extension PageHeader where Action == EmptyView {
    init(_ title: String, detail: String? = nil) {
        self.init(title: title, detail: detail) { EmptyView() }
    }
}

/// A part of a page: a small title, then its card. `accessory` stands at the
/// right end of the title line.
struct PageSection<Content: View, Accessory: View>: View {
    var title: String
    var detail: String?
    @ViewBuilder var content: Content
    @ViewBuilder var accessory: Accessory

    var body: some View {
        VStack(alignment: .leading, spacing: 9) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                Text(title)
                    .font(.system(size: 12, weight: .semibold))
                    .foregroundStyle(Color.inkSecondary)
                    .accessibilityAddTraits(.isHeader)
                if let detail {
                    Text(detail)
                        .font(.small)
                        .monospacedDigit()
                        .foregroundStyle(Color.inkTertiary)
                }
                Spacer(minLength: 0)
                accessory
            }
            .frame(minHeight: 18)
            content
        }
    }
}

extension PageSection where Accessory == EmptyView {
    init(_ title: String, detail: String? = nil, @ViewBuilder content: () -> Content) {
        self.init(title: title, detail: detail, content: content) { EmptyView() }
    }
}

/// A small label over a value that leads, and one quiet line under it.
struct Fact<Value: View, Accessory: View>: View {
    var label: String
    var caption: String?
    @ViewBuilder var value: Value
    @ViewBuilder var accessory: Accessory

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            HStack(spacing: 6) {
                Text(label)
                    .font(.small)
                    .foregroundStyle(Color.inkSecondary)
                Spacer(minLength: 0)
                accessory
            }
            .frame(height: 18)
            value
                .font(.figure)
                .monospacedDigit()
                .lineLimit(1)
                .minimumScaleFactor(0.75)
            if let caption {
                Text(caption)
                    .font(.small)
                    .monospacedDigit()
                    .foregroundStyle(Color.inkSecondary)
                    .lineLimit(1)
                    .truncationMode(.tail)
                    .help(caption)
            }
        }
        .padding(Space.l)
        .frame(maxWidth: .infinity, alignment: .topLeading)
        // The value can hold a control, so the parts stay separate elements.
        .accessibilityElement(children: .contain)
        .accessibilityLabel(label)
    }
}

extension Fact where Accessory == EmptyView {
    init(_ label: String, caption: String? = nil, @ViewBuilder value: () -> Value) {
        self.init(label: label, caption: caption, value: value) { EmptyView() }
    }
}

/// Columns of the same width with a hairline between them.
struct FactColumns<Content: View>: View {
    @ViewBuilder var content: Content

    var body: some View {
        HStack(alignment: .top, spacing: 0) {
            Group(subviews: content) { columns in
                ForEach(columns) { column in
                    if column.id != columns.first?.id { Hairline(vertical: true) }
                    column
                }
            }
        }
        .fixedSize(horizontal: false, vertical: true)
    }
}

// MARK: - Dialog sheets

/// The frame of a sheet over the window: a title, the content, and the
/// buttons at the bottom. No lines between them; the space tells them apart.
struct SheetFrame<Content: View, Footer: View>: View {
    var title: String
    var detail: String?
    @ViewBuilder var content: Content
    @ViewBuilder var footer: Footer

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            VStack(alignment: .leading, spacing: 4) {
                Text(title)
                    .font(.sheetTitle)
                    .accessibilityAddTraits(.isHeader)
                if let detail {
                    Text(cli: detail)
                        .font(.content)
                        .foregroundStyle(Color.inkSecondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .padding(.horizontal, Space.xl)
            .padding(.top, 22)
            .padding(.bottom, Space.l)
            ScrollView {
                content
                    .padding(.horizontal, Space.xl)
                    .padding(.bottom, Space.s)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            .scrollBounceBehavior(.basedOnSize)
            HStack(spacing: 8) { footer }
                .frame(minHeight: 30)
                .padding(.horizontal, Space.xl)
                .padding(.top, Space.m)
                .padding(.bottom, 20)
        }
        .salvoGround(.dialog)
    }
}

/// The line under a field that says what is wrong with it.
struct FieldProblem: View {
    var text: String

    var body: some View {
        Text(text)
            .font(.small)
            .foregroundStyle(Color.textProblem)
            .fixedSize(horizontal: false, vertical: true)
    }
}

/// Something runs: a small wheel and what it is.
struct Working: View {
    var text: String

    init(_ text: String) { self.text = text }

    var body: some View {
        HStack(spacing: 8) {
            ProgressView().controlSize(.small)
            Text(text)
                .font(.content)
                .foregroundStyle(Color.inkSecondary)
        }
        .accessibilityElement(children: .combine)
    }
}

// MARK: - Sparkline

/// A percent value over the last hour, as a line over a soft area.
struct Sparkline: View {
    var values: [Double]
    var color: Color = .stateRunning
    var lineWidth: CGFloat = 1.25
    /// The top of the scale. Processor percent goes to 100.
    var ceiling: Double = 100

    /// Room at the top, so that a quiet machine does not look flat.
    private static func top(_ values: [Double], ceiling: Double) -> Double {
        max(ceiling * 0.25, min(ceiling, (values.max() ?? 0) * 1.15))
    }

    /// Where the value at `index` is drawn.
    static func position(of index: Int, in values: [Double], ceiling: Double, size: CGSize) -> CGPoint {
        let top = top(values, ceiling: ceiling)
        let step = size.width / CGFloat(max(values.count - 1, 1))
        return CGPoint(x: CGFloat(index) * step, y: size.height - 1 - CGFloat(min(values[index], top) / top) * (size.height - 3))
    }

    var body: some View {
        Canvas { context, size in
            guard values.count > 1 else {
                let y = size.height - 1
                context.stroke(Path { $0.move(to: CGPoint(x: 0, y: y)); $0.addLine(to: CGPoint(x: size.width, y: y)) }, with: .color(color.opacity(0.4)), lineWidth: 1)
                return
            }
            let top = Self.top(values, ceiling: ceiling)
            let step = size.width / CGFloat(values.count - 1)
            let points = values.enumerated().map { index, value in
                CGPoint(x: CGFloat(index) * step, y: size.height - 1 - CGFloat(min(value, top) / top) * (size.height - 3))
            }
            var line = Path()
            line.move(to: points[0])
            for index in 1..<points.count {
                let previous = points[index - 1]
                let point = points[index]
                let middle = (previous.x + point.x) / 2
                line.addCurve(to: point, control1: CGPoint(x: middle, y: previous.y), control2: CGPoint(x: middle, y: point.y))
            }
            var area = line
            area.addLine(to: CGPoint(x: size.width, y: size.height))
            area.addLine(to: CGPoint(x: 0, y: size.height))
            area.closeSubpath()
            context.fill(area, with: .linearGradient(
                Gradient(colors: [color.opacity(0.20), color.opacity(0)]),
                startPoint: .zero,
                endPoint: CGPoint(x: 0, y: size.height)
            ))
            context.stroke(line, with: .color(color), style: StrokeStyle(lineWidth: lineWidth, lineCap: .round, lineJoin: .round))
        }
        .accessibilityHidden(true)
    }
}

// MARK: - Progress

/// One mark per step of a start or stop.
struct StepTicks: View {
    var ticks: [OperationProgress.Tick]
    var height: CGFloat = 3

    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.fixedNow) private var fixedNow
    @State private var pulse = false

    var body: some View {
        HStack(spacing: 3) {
            ForEach(Array(ticks.enumerated()), id: \.offset) { _, tick in
                Capsule()
                    .fill(color(tick))
                    .opacity(tick == .current && pulse ? 0.4 : 1)
                    .frame(height: height)
            }
        }
        .animation(.salvo, value: ticks)
        .onAppear {
            guard !reduceMotion, fixedNow == nil else { return }
            withAnimation(.easeInOut(duration: 0.95).repeatForever(autoreverses: true)) { pulse = true }
        }
        .accessibilityElement()
        .accessibilityLabel("Step \(max(1, ticks.filter { $0 == .done }.count + 1)) of \(ticks.count)")
    }

    private func color(_ tick: OperationProgress.Tick) -> Color {
        switch tick {
        case .done: return .stateChanging
        case .current: return .stateChanging
        case .pending: return Color.primary.opacity(0.13)
        case .failed: return .stateProblem
        }
    }
}

/// A running clock for a start or stop: "0:42".
struct Stopwatch: View {
    var since: Date?
    var until: Date?

    var body: some View {
        if let since {
            Ticking { now in
                Text(Format.stopwatch((until ?? now).timeIntervalSince(since)))
                    .monospacedDigit()
                    .contentTransition(.numericText(countsDown: false))
                    .animation(.default, value: Int((until ?? now).timeIntervalSince(since)))
            }
        }
    }
}

// MARK: - Small things

/// A value that the user can copy with one click. It says "Copied" for a moment.
struct CopyButton: View {
    var text: String
    var label: String
    @State private var copied = false

    var body: some View {
        Button {
            Pasteboard.copy(text)
            copied = true
            Task {
                try? await Task.sleep(for: .seconds(1.4))
                copied = false
            }
        } label: {
            Image(systemName: copied ? "checkmark" : "square.on.square")
                .contentTransition(.symbolEffect(.replace))
        }
        .buttonStyle(IconButtonStyle(size: 22))
        .help(copied ? "Copied" : label)
        .accessibilityLabel(label)
    }
}

enum Pasteboard {
    @MainActor
    static func copy(_ text: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }
}

/// A short label: "demo", "spot".
struct Tag: View {
    var text: String
    var color: Color = .inkSecondary

    var body: some View {
        Text(text)
            .font(.system(size: 10.5, weight: .medium))
            .foregroundStyle(color)
            .padding(.horizontal, 6)
            .padding(.vertical, 1.5)
            .background(color.opacity(0.12), in: RoundedRectangle(cornerRadius: 5, style: .continuous))
    }
}

/// Content that is still on its way: a quiet block in its shape.
struct Placeholder: View {
    var width: CGFloat?
    var height: CGFloat = 12

    var body: some View {
        RoundedRectangle(cornerRadius: 4, style: .continuous)
            .fill(Color.primary.opacity(0.08))
            .frame(width: width, height: height)
            .accessibilityHidden(true)
    }
}
