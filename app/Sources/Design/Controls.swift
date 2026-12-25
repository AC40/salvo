import SwiftUI

// The controls of the app's own: buttons, fields, choices, menus and chips.
// Every one of them has the corner of the mark's block, so a screen reads as
// one piece.

// MARK: - Buttons

/// The text buttons. A screen has one `.primary` at most.
struct SalvoButtonStyle: ButtonStyle {
    enum Kind {
        /// The one thing to do here.
        case primary
        /// The thing to do in a row of a list, where solid buttons would shout.
        case tinted
        case quiet
        /// Deletes something, after the user asked for it.
        case danger
        /// Text only. For the way out and for "more".
        case plain
    }

    enum Size {
        case small, regular, large

        var height: CGFloat { self == .small ? 24 : self == .regular ? 30 : 40 }
        var padding: CGFloat { self == .small ? 10 : self == .regular ? 14 : 24 }
        var corner: CGFloat { self == .small ? 7 : self == .regular ? 8 : 11 }
        var font: Font { .system(size: self == .small ? 12 : self == .regular ? 13 : 14, weight: self == .large ? .semibold : .medium) }
    }

    var kind: Kind = .primary
    var size: Size = .regular
    var wide = false
    @Environment(\.isEnabled) private var isEnabled

    func makeBody(configuration: Configuration) -> some View {
        Face(configuration: configuration, kind: kind, size: size, wide: wide, isEnabled: isEnabled)
    }

    private struct Face: View {
        let configuration: Configuration
        let kind: Kind
        let size: Size
        let wide: Bool
        let isEnabled: Bool
        @State private var hovering = false

        var body: some View {
            let shape = RoundedRectangle(cornerRadius: size.corner, style: .continuous)
            configuration.label
                .font(size.font)
                .lineLimit(1)
                .padding(.horizontal, kind == .plain ? 6 : size.padding)
                .frame(maxWidth: wide ? .infinity : nil, minHeight: size.height)
                .foregroundStyle(ink)
                .background(ground, in: shape)
                .opacity(isEnabled ? 1 : 0.4)
                .contentShape(shape)
                .onHover { hovering = $0 }
                .animation(.quick, value: hovering)
        }

        private var pressed: Bool { configuration.isPressed }

        private var ink: Color {
            switch kind {
            case .primary, .danger: return .white
            case .tinted: return .salvoAccent
            case .quiet: return .ink
            case .plain: return hovering || pressed ? .ink : .inkSecondary
            }
        }

        private var ground: AnyShapeStyle {
            switch kind {
            case .primary: return AnyShapeStyle(Color.accentFill.opacity(pressed ? 0.8 : hovering ? 0.9 : 1))
            case .danger: return AnyShapeStyle(Color(nsColor: NSColor(hex: 0xDC2626)).opacity(pressed ? 0.8 : hovering ? 0.9 : 1))
            case .tinted: return AnyShapeStyle(Color.salvoAccent.opacity(pressed ? 0.24 : hovering ? 0.19 : 0.12))
            case .quiet: return AnyShapeStyle(Color.quietFill(pressed ? 2 : hovering ? 1 : 0))
            case .plain: return AnyShapeStyle(Color.primary.opacity(pressed ? 0.08 : 0))
            }
        }
    }
}

extension ButtonStyle where Self == SalvoButtonStyle {
    static func salvo(_ kind: SalvoButtonStyle.Kind = .primary, _ size: SalvoButtonStyle.Size = .regular, wide: Bool = false) -> SalvoButtonStyle {
        SalvoButtonStyle(kind: kind, size: size, wide: wide)
    }
}

/// A small icon button for a quick action. It shows its ground on hover.
struct IconButtonStyle: ButtonStyle {
    var size: CGFloat = 26
    @Environment(\.isEnabled) private var isEnabled

    func makeBody(configuration: Configuration) -> some View {
        IconBody(configuration: configuration, size: size, isEnabled: isEnabled)
    }

    private struct IconBody: View {
        let configuration: Configuration
        let size: CGFloat
        let isEnabled: Bool
        @State private var hovering = false

        var body: some View {
            configuration.label
                .font(.system(size: size * 0.5, weight: .medium))
                .foregroundStyle(hovering ? Color.ink : Color.inkSecondary)
                .frame(width: size, height: size)
                .background(Color.primary.opacity(configuration.isPressed ? 0.16 : hovering ? 0.09 : 0), in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                .opacity(isEnabled ? 1 : 0.35)
                .onHover { hovering = $0 }
                .contentShape(Rectangle())
        }
    }
}

// MARK: - Menus

/// Knows whether the menu of a view is open. A `Menu` tells nobody, so a view
/// cannot keep its pressed look. A menu that begins while the pointer is on
/// the view is its own; its submenus send their own notifications.
private struct MenuTracker: ViewModifier {
    var hovering: Bool
    @Binding var isOpen: Bool
    @State private var menu: ObjectIdentifier?

    func body(content: Content) -> some View {
        content
            .onReceive(NotificationCenter.default.publisher(for: NSMenu.didBeginTrackingNotification)) { note in
                guard hovering, menu == nil, let opened = note.object as? NSMenu else { return }
                menu = ObjectIdentifier(opened)
                isOpen = true
            }
            .onReceive(NotificationCenter.default.publisher(for: NSMenu.didEndTrackingNotification)) { note in
                guard let closed = note.object as? NSMenu, ObjectIdentifier(closed) == menu else { return }
                menu = nil
                isOpen = false
            }
    }
}

/// The label as it is. The plain style dims it while the menu is open, over
/// the ground of the open state.
private struct LabelOnly: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View { configuration.label }
}

/// A button with a symbol that opens a menu, in the look of `IconButtonStyle`:
/// a light ground under the pointer, and the darker ground of a pressed
/// button while its menu is open, as in the menus of macOS.
struct IconMenu<Items: View>: View {
    let systemImage: String
    var width: CGFloat = 26
    var height: CGFloat = 26
    /// Half the width when not set, as in `IconButtonStyle`.
    var symbolSize: CGFloat?
    var weight: Font.Weight = .medium
    var cornerRadius: CGFloat = 7
    /// A ground at rest, for a menu that stands next to text buttons.
    var filled = false
    @ViewBuilder let items: () -> Items

    @State private var hovering = false
    @State private var isOpen = false

    var body: some View {
        Menu {
            items()
        } label: {
            Image(systemName: systemImage)
                .font(.system(size: symbolSize ?? width * 0.5, weight: weight))
                .foregroundStyle(hovering || isOpen ? Color.ink : Color.inkSecondary)
                .frame(width: width, height: height)
                .background(filled ? Color.quietFill(isOpen ? 2 : hovering ? 1 : 0) : Color.primary.opacity(isOpen ? 0.16 : hovering ? 0.10 : 0), in: RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
                .contentShape(Rectangle())
        }
        .menuStyle(.button)
        .buttonStyle(LabelOnly())
        .menuIndicator(.hidden)
        .fixedSize()
        .onHover { hovering = $0 }
        .modifier(MenuTracker(hovering: hovering, isOpen: $isOpen))
    }
}

/// A few words in the accent that open a menu: a small action beside a value.
struct TextMenu<Items: View>: View {
    var title: String
    @ViewBuilder var items: () -> Items
    @State private var hovering = false

    var body: some View {
        Menu {
            items()
        } label: {
            Text(title)
                .font(.system(size: 12, weight: .medium))
                .foregroundStyle(Color.salvoAccent)
                .underline(hovering)
                .contentShape(Rectangle())
        }
        .menuStyle(.button)
        .buttonStyle(LabelOnly())
        .menuIndicator(.hidden)
        .fixedSize()
        .onHover { hovering = $0 }
    }
}

/// A value that opens a menu to change it: "After 30 minutes ⌄". The items are
/// buttons, or an inline picker, which marks the current one.
struct ValueMenu<Label: View, Items: View>: View {
    /// For VoiceOver: what the value is.
    var name: String
    @ViewBuilder var items: () -> Items
    @ViewBuilder var label: () -> Label

    @Environment(\.isEnabled) private var isEnabled
    @State private var hovering = false
    @State private var isOpen = false

    var body: some View {
        Menu {
            items()
        } label: {
            HStack(spacing: 6) {
                label()
                    .font(.content)
                    .lineLimit(1)
                Image(systemName: "chevron.up.chevron.down")
                    .font(.system(size: 9, weight: .semibold))
                    .foregroundStyle(Color.inkSecondary)
            }
            .padding(.horizontal, 10)
            .frame(height: 28)
            .background(Color.quietFill(isOpen ? 2 : hovering ? 1 : 0), in: RoundedRectangle(cornerRadius: Metrics.controlCorner, style: .continuous))
            .opacity(isEnabled ? 1 : 0.45)
            .contentShape(Rectangle())
        }
        .menuStyle(.button)
        .buttonStyle(LabelOnly())
        .menuIndicator(.hidden)
        .fixedSize()
        .onHover { hovering = $0 }
        .modifier(MenuTracker(hovering: hovering, isOpen: $isOpen))
        .accessibilityLabel(name)
    }
}

extension ValueMenu where Label == Text, Items == AnyView {
    /// One of a few values, by name.
    init<Value: Hashable>(_ name: String, selection: Binding<Value>, options: [Value], title: @escaping (Value) -> String) {
        self.name = name
        items = {
            AnyView(
                Picker(name, selection: selection) {
                    ForEach(options, id: \.self) { Text(title($0)).tag($0) }
                }
                .pickerStyle(.inline)
                .labelsHidden()
            )
        }
        label = { Text(title(selection.wrappedValue)) }
    }
}

// MARK: - Choices

/// A few choices side by side: the pages of a machine, terminal or editor.
/// The lit part slides to the new choice. The arrow keys move it.
struct ChoiceBar<Value: Hashable>: View {
    var name: String
    @Binding var selection: Value
    var options: [Value]
    /// Fills the width, with equal parts.
    var wide = false
    var title: (Value) -> String

    @Namespace private var space
    @Environment(\.isEnabled) private var isEnabled
    @FocusState private var focused: Bool

    init(_ name: String, selection: Binding<Value>, options: [Value], wide: Bool = false, title: @escaping (Value) -> String) {
        self.name = name
        _selection = selection
        self.options = options
        self.wide = wide
        self.title = title
    }

    var body: some View {
        HStack(spacing: 2) {
            ForEach(options, id: \.self) { option in
                let on = option == selection
                Button { choose(option) } label: {
                    Text(title(option))
                        .font(.system(size: 12.5, weight: .medium))
                        .foregroundStyle(on ? Color.ink : Color.inkSecondary)
                        .lineLimit(1)
                        .padding(.horizontal, 12)
                        .frame(maxWidth: wide ? .infinity : nil)
                        .frame(height: 24)
                        .background { if on { ChoiceLight().matchedGeometryEffect(id: "light", in: space) } }
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
            }
        }
        .padding(2)
        .background(Color.control, in: RoundedRectangle(cornerRadius: Metrics.controlCorner, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: Metrics.controlCorner + 2, style: .continuous)
                .strokeBorder(Color.salvoAccent, lineWidth: 1.5)
                .padding(-2)
                .opacity(focused ? 1 : 0)
        )
        .opacity(isEnabled ? 1 : 0.5)
        // As a button: it takes the keyboard only from a person who moves
        // through the controls with Tab.
        .focusable(interactions: .activate)
        .focusEffectDisabled()
        .focused($focused)
        .onMoveCommand { direction in
            guard let index = options.firstIndex(of: selection) else { return }
            let next = index + (direction == .left || direction == .up ? -1 : 1)
            if options.indices.contains(next) { choose(options[next]) }
        }
        .accessibilityRepresentation {
            Picker(name, selection: $selection) {
                ForEach(options, id: \.self) { Text(title($0)).tag($0) }
            }
        }
    }

    private func choose(_ option: Value) {
        withAnimation(.smooth(duration: 0.2)) { selection = option }
    }
}

/// The lit part of a choice.
struct ChoiceLight: View {
    var corner: CGFloat = 6

    var body: some View {
        RoundedRectangle(cornerRadius: corner, style: .continuous)
            .fill(Color.raised)
            .shadow(color: .black.opacity(0.10), radius: 1.5, y: 0.5)
    }
}

/// The sign of a row that is chosen from a list: a check in the accent, or an
/// empty ring.
struct ChoiceMark: View {
    var isOn: Bool

    var body: some View {
        Image(systemName: isOn ? "checkmark.circle.fill" : "circle")
            .font(.system(size: 16))
            .foregroundStyle(isOn ? AnyShapeStyle(Color.salvoAccent) : AnyShapeStyle(Color.inkTertiary.opacity(0.7)))
            .accessibilityHidden(true)
    }
}

/// One of many things that are on or off: a tool with its mark.
struct Chip: View {
    var title: String
    var brand: String?
    @Binding var isOn: Bool
    @State private var hovering = false
    @Environment(\.isEnabled) private var isEnabled

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: Metrics.controlCorner, style: .continuous)
        Button { isOn.toggle() } label: {
            HStack(spacing: 6) {
                if let brand { BrandMark(id: brand, size: 14, quiet: !isOn) }
                Text(title)
                    .font(.system(size: 12.5, weight: .medium))
                    .foregroundStyle(isOn ? Color.ink : Color.inkSecondary)
            }
            .padding(.horizontal, 10)
            .frame(height: 28)
            .background(isOn ? Color.accentSoft : hovering ? Color.hoverFill : .clear, in: shape)
            .overlay(shape.strokeBorder(isOn ? Color.salvoAccent.opacity(0.55) : Color.hairline, lineWidth: 1))
            .contentShape(shape)
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .animation(.quick, value: isOn)
        .accessibilityLabel(title)
        .accessibilityAddTraits(isOn ? [.isSelected, .isToggle] : .isToggle)
    }
}

/// Puts views next to each other and starts a new line when one is full.
struct FlowLayout: Layout {
    var spacing: CGFloat = 6

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let lines = lines(width: proposal.width ?? .infinity, subviews: subviews)
        return CGSize(
            width: proposal.width ?? lines.map(\.width).max() ?? 0,
            height: lines.map(\.height).reduce(0, +) + spacing * CGFloat(max(0, lines.count - 1))
        )
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        var y = bounds.minY
        for line in lines(width: bounds.width, subviews: subviews) {
            var x = bounds.minX
            for index in line.items {
                let size = subviews[index].sizeThatFits(.unspecified)
                subviews[index].place(at: CGPoint(x: x, y: y + (line.height - size.height) / 2), proposal: ProposedViewSize(size))
                x += size.width + spacing
            }
            y += line.height + spacing
        }
    }

    private struct Line {
        var items: [Int] = []
        var width: CGFloat = 0
        var height: CGFloat = 0
    }

    private func lines(width: CGFloat, subviews: Subviews) -> [Line] {
        var lines: [Line] = [Line()]
        for (index, view) in subviews.enumerated() {
            let size = view.sizeThatFits(.unspecified)
            let gap = lines[lines.count - 1].items.isEmpty ? 0 : spacing
            if !lines[lines.count - 1].items.isEmpty, lines[lines.count - 1].width + gap + size.width > width {
                lines.append(Line())
            }
            let last = lines.count - 1
            lines[last].width += (lines[last].items.isEmpty ? 0 : spacing) + size.width
            lines[last].height = max(lines[last].height, size.height)
            lines[last].items.append(index)
        }
        return lines
    }
}

// MARK: - Fields

private struct FieldLook: ViewModifier {
    var isMono: Bool
    @FocusState private var focused: Bool

    func body(content: Content) -> some View {
        let shape = RoundedRectangle(cornerRadius: Metrics.controlCorner, style: .continuous)
        content
            .textFieldStyle(.plain)
            .font(isMono ? .code : .content)
            .focused($focused)
            .padding(.horizontal, 10)
            .frame(height: 30)
            .background(Color.field, in: shape)
            .overlay(shape.strokeBorder(focused ? Color.salvoAccent : Color.fieldLine, lineWidth: focused ? 1.5 : 1))
            .animation(.quick, value: focused)
    }
}

extension View {
    /// The look of a text field.
    func salvoField(mono: Bool = false) -> some View { modifier(FieldLook(isMono: mono)) }
}

/// The on and off switch at the right of a row.
struct RowSwitch: View {
    var label: String
    @Binding var isOn: Bool

    var body: some View {
        Toggle(label, isOn: $isOn)
            .toggleStyle(.switch)
            .controlSize(.small)
            .labelsHidden()
    }
}
