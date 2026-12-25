import AppKit
import SwiftUI

// An icon of the user's choice for a machine, to tell machines apart at a
// glance. The icons are system symbols, so they draw in the state colors and
// have an outline and a solid form, as Salvo's own block has.

struct MachineIcon: Identifiable, Hashable {
    /// The name of the system symbol. This is what the app saves.
    var symbol: String
    /// For the tooltip and for VoiceOver.
    var title: String

    var id: String { symbol }

    static let all: [MachineIcon] = [
        // Machines
        MachineIcon(symbol: "server.rack", title: "Server"),
        MachineIcon(symbol: "cpu", title: "Processor"),
        MachineIcon(symbol: "memorychip", title: "Memory"),
        MachineIcon(symbol: "externaldrive", title: "Drive"),
        MachineIcon(symbol: "desktopcomputer", title: "Desktop"),
        MachineIcon(symbol: "terminal", title: "Terminal"),
        // Work
        MachineIcon(symbol: "chevron.left.forwardslash.chevron.right", title: "Code"),
        MachineIcon(symbol: "hammer", title: "Build"),
        MachineIcon(symbol: "wrench.and.screwdriver", title: "Tools"),
        MachineIcon(symbol: "shippingbox", title: "Package"),
        MachineIcon(symbol: "cube", title: "Cube"),
        MachineIcon(symbol: "flask", title: "Tests"),
        MachineIcon(symbol: "ladybug", title: "Bugs"),
        // Agents and media
        MachineIcon(symbol: "brain", title: "Brain"),
        MachineIcon(symbol: "sparkles", title: "Sparkles"),
        MachineIcon(symbol: "eye", title: "Eye"),
        MachineIcon(symbol: "film", title: "Film"),
        MachineIcon(symbol: "photo", title: "Picture"),
        MachineIcon(symbol: "gamecontroller", title: "Game"),
        MachineIcon(symbol: "network", title: "Network"),
        // Business
        MachineIcon(symbol: "chart.bar", title: "Chart"),
        MachineIcon(symbol: "doc.text", title: "Document"),
        MachineIcon(symbol: "book", title: "Book"),
        MachineIcon(symbol: "briefcase", title: "Work"),
        MachineIcon(symbol: "building.2", title: "Company"),
        MachineIcon(symbol: "cart", title: "Shop"),
        MachineIcon(symbol: "globe", title: "Globe"),
        // Free
        MachineIcon(symbol: "bolt", title: "Bolt"),
        MachineIcon(symbol: "flame", title: "Flame"),
        MachineIcon(symbol: "leaf", title: "Leaf"),
        MachineIcon(symbol: "moon", title: "Moon"),
        MachineIcon(symbol: "star", title: "Star"),
        MachineIcon(symbol: "heart", title: "Heart"),
        MachineIcon(symbol: "paperplane", title: "Paper plane"),
    ]
}

/// The icons to choose from, with Salvo's own mark as the first one.
struct MachineIconPicker: View {
    let machine: String
    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss

    private static let columns = Array(repeating: GridItem(.fixed(30), spacing: 4), count: 7)

    var body: some View {
        let current = app.preferences.machineIcons[machine]
        VStack(alignment: .leading, spacing: 10) {
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Text("Icon of \(machine)")
                    .font(.system(size: 12, weight: .semibold))
                    .lineLimit(1)
                    .truncationMode(.middle)
                Spacer(minLength: 0)
                Text("Only on this Mac")
                    .font(.system(size: 11.5))
                    .foregroundStyle(Color.inkSecondary)
            }
            LazyVGrid(columns: Self.columns, spacing: 4) {
                IconCell(title: "Salvo's mark", isSelected: current == nil) {
                    choose(nil)
                } picture: {
                    Image(nsImage: MenuBarGlyph.image(.present))
                        .renderingMode(.template)
                }
                ForEach(MachineIcon.all) { icon in
                    IconCell(title: icon.title, isSelected: current == icon.symbol) {
                        choose(icon.symbol)
                    } picture: {
                        Image(systemName: icon.symbol)
                            .symbolVariant(.fill)
                            .font(.system(size: 14, weight: .medium))
                    }
                }
            }
        }
        .padding(14)
        .fixedSize()
    }

    private func choose(_ symbol: String?) {
        withAnimation(.salvo) {
            app.preferences.machineIcons[machine] = symbol
        }
        dismiss()
    }
}

private struct IconCell<Picture: View>: View {
    var title: String
    var isSelected: Bool
    var action: () -> Void
    @ViewBuilder var picture: Picture
    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            picture
                .foregroundStyle(isSelected ? Color.onAccent : hovering ? Color.primary : Color.inkSecondary)
                .frame(width: 30, height: 30)
                .background(
                    isSelected ? Color.salvoAccent : Color.primary.opacity(hovering ? 0.09 : 0),
                    in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                )
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .animation(.easeOut(duration: 0.12), value: hovering)
        .help(title)
        .accessibilityLabel(title)
        .accessibilityAddTraits(isSelected ? [.isSelected] : [])
    }
}

/// The mark of a machine as the way to its icons: a click opens the picker.
struct MachineMarkButton: View {
    let machine: String
    var state: MachineState
    var progress: Double?
    var size: CGFloat = 44
    @Environment(AppModel.self) private var app
    @State private var hovering = false

    var body: some View {
        let isOpen = Binding(
            get: { app.iconPicker == machine },
            set: { open in if !open, app.iconPicker == machine { app.iconPicker = nil } }
        )
        Button {
            app.iconPicker = machine
        } label: {
            MachineMark(state: state, progress: progress, size: size, icon: app.preferences.machineIcons[machine])
                .padding(5)
                .background(Color.primary.opacity(hovering || isOpen.wrappedValue ? 0.07 : 0), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .padding(-5)
        .onHover { hovering = $0 }
        .animation(.easeOut(duration: 0.12), value: hovering)
        .help("Choose an icon for \(machine)")
        .accessibilityLabel("Icon of \(machine). \(state.word)")
        .accessibilityHint("Opens the icons to choose from")
        .popover(isPresented: isOpen, arrowEdge: .bottom) {
            MachineIconPicker(machine: machine)
                .environment(app)
        }
    }
}
