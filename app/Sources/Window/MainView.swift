import SwiftUI

/// The main window: the machines, then Costs, Clouds and Health.
struct MainView: View {
    @Environment(AppModel.self) private var app

    var body: some View {
        @Bindable var app = app
        NavigationSplitView {
            Sidebar()
                .navigationSplitViewColumnWidth(min: 200, ideal: 220, max: 280)
        } detail: {
            ZStack {
                Color.canvas.ignoresSafeArea()
                detail
            }
            .frame(minWidth: 600)
        }
        .containerBackground(Color.canvas, for: .window)
        .sheet(item: $app.sheet) { sheet in
            switch sheet {
            case .newMachine:
                NewMachineSheet()
            case .addServer:
                AddServerSheet()
            case .login(let machine, let tool):
                LoginSheet(machine: machine, tool: tool)
            case .connectCloud:
                ConnectCloudSheet()
            }
        }
        .onChange(of: app.store.machines.map(\.name)) { _, names in
            // The selected machine is gone: show the next best thing.
            if case .machine(let name) = app.selection, !names.contains(name) {
                app.selection = names.first.map { .machine($0) } ?? .costs
            }
        }
    }

    @ViewBuilder
    private var detail: some View {
        switch app.selection {
        case .machine(let name):
            if let machine = app.store.machine(name) {
                MachineDetailView(machine: machine)
                    .id(name)
            } else {
                NoMachinesView()
            }
        case .costs:
            CostsView()
        case .clouds:
            CloudsView()
        case .health:
            HealthView()
        case nil:
            NoMachinesView()
        }
    }
}

/// The machines, then the three pages about all of them. The app draws the
/// rows itself: the system's list paints the chosen row in the accent of the
/// Mac, under the green and amber marks and the gray prices.
private struct Sidebar: View {
    @Environment(AppModel.self) private var app
    @FocusState private var focused: Bool

    private static let pages: [(item: SidebarItem, title: String, symbol: String)] = [
        (.costs, "Costs", "chart.bar.fill"),
        (.clouds, "Clouds", "cloud.fill"),
        (.health, "Health", "heart.fill"),
    ]

    var body: some View {
        let store = app.store
        ScrollView {
            VStack(alignment: .leading, spacing: 2) {
                // The way to a new machine is at the list that it joins, as
                // in the panel: one plus, the same two choices.
                HStack(spacing: 0) {
                    title("Machines")
                    Spacer(minLength: 4)
                    AddMachineMenu()
                }
                .padding(.trailing, 6)
                ForEach(store.machines) { machine in
                    row(.machine(machine.name)) { SidebarMachineRow(machine: machine) }
                        .contextMenu { MachineMenuItems(machine: machine, showsOpenWindow: false) }
                }
                if store.hasMachines, store.machines.isEmpty {
                    Text("No machines yet")
                        .font(.content)
                        .foregroundStyle(Color.inkSecondary)
                        .padding(.horizontal, 10)
                        .frame(height: 30)
                }
                title("Salvo")
                    .padding(.top, 18)
                ForEach(Self.pages, id: \.item) { page in
                    row(page.item) {
                        SidebarPageRow(title: page.title, symbol: page.symbol, count: page.item == .health ? openFindings(store) : 0)
                    }
                }
            }
            .padding(.horizontal, 10)
            .padding(.bottom, 12)
        }
        .scrollBounceBehavior(.basedOnSize)
        .foregroundStyle(Color.ink)
        // The arrow keys go through the rows, as in a list.
        .focusable()
        .focusEffectDisabled()
        .focused($focused)
        .onMoveCommand { move($0) }
        .onAppear { focused = true }
        .navigationTitle("Salvo")
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Sidebar")
    }

    private func title(_ text: String) -> some View {
        Text(text)
            .font(.system(size: 11, weight: .semibold))
            .foregroundStyle(Color.inkSecondary)
            .padding(.leading, 10)
            .frame(height: 24)
            .accessibilityAddTraits(.isHeader)
    }

    private func row(_ item: SidebarItem, @ViewBuilder label: () -> some View) -> some View {
        let on = app.selection == item
        return Button {
            app.selection = item
            focused = true
        } label: {
            label()
        }
        .buttonStyle(SidebarRowStyle(isOn: on))
        // Tab goes past the rows; the arrows are the way through them.
        .focusable(false)
        .accessibilityAddTraits(on ? [.isSelected] : [])
    }

    private func move(_ direction: MoveCommandDirection) {
        let items = app.store.machines.map { SidebarItem.machine($0.name) } + Self.pages.map(\.item)
        guard direction == .up || direction == .down else { return }
        guard let current = app.selection, let index = items.firstIndex(of: current) else {
            app.selection = items.first
            return
        }
        let next = index + (direction == .up ? -1 : 1)
        if items.indices.contains(next) { app.selection = items[next] }
    }

    private func openFindings(_ store: Store) -> Int {
        (store.doctor?.findings ?? []).filter { $0.level != .ok }.count
    }
}

private struct SidebarRowStyle: ButtonStyle {
    var isOn: Bool

    func makeBody(configuration: Configuration) -> some View { Face(configuration: configuration, isOn: isOn) }

    private struct Face: View {
        let configuration: Configuration
        let isOn: Bool
        @State private var hovering = false

        var body: some View {
            let shape = RoundedRectangle(cornerRadius: 8, style: .continuous)
            configuration.label
                .font(.system(size: 13, weight: isOn ? .medium : .regular))
                .padding(.horizontal, 10)
                .frame(maxWidth: .infinity, minHeight: 32, alignment: .leading)
                .background(Color.primary.opacity(isOn ? 0.10 : hovering ? 0.05 : 0), in: shape)
                .contentShape(shape)
                .onHover { hovering = $0 }
        }
    }
}

/// The plus in the header of the machines: a new machine, or a server that
/// the user has already. The same menu as the plus of the panel.
private struct AddMachineMenu: View {
    @Environment(AppModel.self) private var app

    var body: some View {
        IconMenu(systemImage: "plus", width: 22, height: 20, symbolSize: 11, weight: .semibold, cornerRadius: 6) {
            Button("New Machine…", systemImage: "plus") { app.newMachine() }
            Button("Add Existing Server…", systemImage: "server.rack") { app.addServer() }
        }
        .help("New machine, or an existing one")
        .accessibilityLabel("Add a machine")
    }
}

/// A page of the sidebar. Its symbol has the width of a machine's mark, so
/// that all names stand in one line.
private struct SidebarPageRow: View {
    var title: String
    var symbol: String
    /// Things that need a look.
    var count = 0

    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: symbol)
                .font(.system(size: 12))
                .foregroundStyle(Color.inkSecondary)
                .frame(width: 16)
                .accessibilityHidden(true)
            Text(title)
            Spacer(minLength: 4)
            if count > 0 {
                Text("\(count)")
                    .font(.caption)
                    .monospacedDigit()
                    .foregroundStyle(Color.textChanging)
            }
        }
        .accessibilityElement()
        .accessibilityLabel(count > 0 ? "\(title), \(count) open" : title)
    }
}

private struct SidebarMachineRow: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app

    var body: some View {
        let state = app.store.state(of: machine)
        HStack(spacing: 8) {
            MachineMark(state: state, size: 16, icon: app.preferences.machineIcons[machine.name])
            Text(machine.name)
                .lineLimit(1)
                .truncationMode(.middle)
            Spacer(minLength: 4)
            if state == .running, !machine.existing, let hourly = machine.hourly {
                Text(Format.hourly(hourly, machine.currency))
                    .font(.system(size: 11))
                    .monospacedDigit()
                    .foregroundStyle(Color.inkSecondary)
            } else if state.isChanging {
                Text(state.word)
                    .font(.system(size: 11))
                    .foregroundStyle(Color.inkSecondary)
            }
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel("\(machine.name), \(state.word)")
    }
}

/// The window with no machine to show.
struct NoMachinesView: View {
    @Environment(AppModel.self) private var app

    var body: some View {
        let connected = app.store.accounts?.isEmpty == false
        VStack(spacing: 0) {
            MachineMark(state: .off, size: 64)
                .padding(.bottom, 20)
            Text(connected ? "Make your first machine" : "Connect a cloud to begin")
                .font(.pageTitle)
                .padding(.bottom, 6)
            Text("It exists only while you work. Your files stay.")
                .font(.content)
                .foregroundStyle(Color.inkSecondary)
                .padding(.bottom, 24)
            Button(connected ? "New Machine" : "Set Up Salvo") {
                if connected { app.newMachine() } else { app.showOnboarding() }
            }
            .buttonStyle(.salvo(.primary, .large))
            .keyboardShortcut(.defaultAction)
            .padding(.bottom, 8)
            Button("Add an existing server") { app.addServer() }
                .buttonStyle(.salvo(.plain))
                .help("Salvo watches it and sets up its tools. It never deletes it.")
        }
        .padding(40)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .salvoGround()
        .navigationTitle("Salvo")
        .toolbar(removing: .title)
        .toolbarBackgroundVisibility(.hidden, for: .windowToolbar)
    }
}
