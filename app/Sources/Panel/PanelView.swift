import SwiftUI

/// The panel under the menu bar item. It shows the last known state at once
/// and never waits for a refresh.
struct PanelView: View {
    @Environment(AppModel.self) private var app

    private var store: Store { app.store }

    var body: some View {
        VStack(spacing: 0) {
            PanelHeader()
            if app.showsMenuBarNotice {
                MenuBarNotice()
                    .padding(.horizontal, 12)
                    .padding(.bottom, 6)
            }
            if let error = store.connectionError {
                Notice(kind: .error, message: error.message, hint: error.hint, compact: true)
                    .padding(.horizontal, 12)
                    .padding(.bottom, 6)
            }
            content
            PanelFooter()
        }
        .frame(width: Metrics.panelWidth)
    }

    @ViewBuilder
    private var content: some View {
        if !store.hasMachines {
            // The first look runs. It takes a moment only at the first launch.
            VStack(alignment: .leading, spacing: 14) {
                ForEach(0..<2, id: \.self) { _ in
                    HStack(spacing: 10) {
                        Placeholder(width: 18, height: 18)
                        VStack(alignment: .leading, spacing: 6) {
                            Placeholder(width: 90, height: 11)
                            Placeholder(width: 220, height: 10)
                        }
                        Spacer()
                    }
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 14)
            .accessibilityLabel("Looking for your machines")
        } else if store.machines.isEmpty {
            PanelEmptyState()
        } else {
            ScrollViewReader { proxy in
                ScrollView {
                    VStack(spacing: 0) {
                        ForEach(store.machines) { machine in
                            MachineRow(machine: machine)
                                .id(machine.name)
                        }
                    }
                    .padding(.horizontal, 8)
                    .padding(.bottom, 6)
                }
                .scrollBounceBehavior(.basedOnSize)
                .frame(maxHeight: 520)
                .fixedSize(horizontal: false, vertical: true)
                .onChange(of: app.panelSelection) { _, name in
                    // The arrow keys can go past the visible rows.
                    if let name { withAnimation(.easeOut(duration: 0.15)) { proxy.scrollTo(name) } }
                }
            }
        }
    }
}

/// The menu bar is full and macOS hides Salvo's item. Shown once.
struct MenuBarNotice: View {
    @Environment(AppModel.self) private var app

    var body: some View {
        Notice(
            kind: .info,
            message: "Your menu bar is full, so macOS hides Salvo's item.",
            hint: "Open Salvo from Spotlight instead: it shows its window. To make room, quit a menu bar app that you do not need.",
            compact: true
        ) {
            Button("OK") { withAnimation(.salvo) { app.showsMenuBarNotice = false } }
                .buttonStyle(.salvo(.quiet, .small))
        }
    }
}

private struct PanelHeader: View {
    @Environment(AppModel.self) private var app

    var body: some View {
        let store = app.store
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text("Salvo")
                .font(.system(size: 13, weight: .semibold))
            if app.isDemo {
                Tag(text: "demo cloud", color: .salvoAccent)
            }
            Spacer(minLength: 8)
            Text(headline(store))
                .font(.system(size: 12))
                .monospacedDigit()
                .foregroundStyle(Color.inkSecondary)
                .contentTransition(.numericText())
                .animation(.default, value: store.runningCount)
            IconMenu(systemImage: "plus", width: 24, height: 24) {
                Button("New Machine…", systemImage: "plus") { app.newMachine() }
                Button("Add Existing Server…", systemImage: "server.rack") { app.addServer() }
            }
            .help("New machine, or an existing one")
            .accessibilityLabel("Add a machine")
            .alignmentGuide(.firstTextBaseline) { $0[.bottom] - 7 }
        }
        .padding(.leading, 20)
        .padding(.trailing, 16)
        .padding(.top, 12)
        .padding(.bottom, 8)
    }

    private func headline(_ store: Store) -> String {
        guard store.hasMachines, !store.machines.isEmpty else { return "" }
        let running = store.runningCount
        // A server of the user's own is not Salvo's to pay for or to count.
        if running == 0 { return store.watchedCount > 0 ? "" : "Nothing runs" }
        let currency = store.machines.first { $0.currency != nil }?.currency
        return "\(running) running · \(Format.hourly(store.hourlyBurn, currency))"
    }
}

private struct PanelEmptyState: View {
    @Environment(AppModel.self) private var app

    var body: some View {
        let connected = app.store.accounts?.isEmpty == false
        VStack(spacing: 0) {
            MachineMark(state: .off, size: 48)
                .padding(.bottom, 14)
            Text(connected ? "No machines yet" : "Welcome to Salvo")
                .font(.system(size: 15, weight: .semibold))
                .padding(.bottom, 4)
            Text("Cloud machines that exist only while you work.")
                .font(.small)
                .foregroundStyle(Color.inkSecondary)
                .multilineTextAlignment(.center)
                .fixedSize(horizontal: false, vertical: true)
                .padding(.bottom, 16)
            Button(connected ? "New Machine" : "Set Up Salvo") {
                if connected {
                    app.newMachine()
                } else {
                    app.closePanel()
                    app.showOnboarding()
                }
            }
            .buttonStyle(.salvo())
            .padding(.bottom, 4)
            Button("Add an existing server") { app.addServer() }
                .buttonStyle(.salvo(.plain, .small))
        }
        .padding(.horizontal, 28)
        .padding(.top, 18)
        .padding(.bottom, 20)
        .frame(maxWidth: .infinity)
    }
}

/// The spend of this month and what Salvo saved, and the way out of the panel.
struct PanelFooter: View {
    @Environment(AppModel.self) private var app

    var body: some View {
        let cost = app.store.cost
        VStack(spacing: 0) {
            Hairline()
            HStack(spacing: 4) {
                Button {
                    app.open(.costs)
                } label: {
                    HStack(alignment: .firstTextBaseline, spacing: 4) {
                        if let cost {
                            // The current month when the CLI sends it, else the last 30 days.
                            let total = cost.month?.total ?? cost.total
                            let saved = cost.month != nil ? cost.month?.saved : cost.saved
                            Text(Format.money(total, cost.currency))
                                .fontWeight(.semibold)
                                .contentTransition(.numericText())
                            Text(Self.period(cost))
                                .foregroundStyle(Color.inkSecondary)
                            if let saved, saved >= 0.01 {
                                Text("· \(Format.money(saved, cost.currency)) saved")
                                    .foregroundStyle(Color.inkSecondary)
                                    .help("Compared with the same machines running the whole time")
                            }
                        } else {
                            Text("Costs").fontWeight(.medium)
                        }
                    }
                    .font(.small)
                    .monospacedDigit()
                    .lineLimit(1)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help("Show the costs")
                .accessibilityLabel(costLabel(cost))

                Button {
                    app.open()
                } label: {
                    Image(systemName: "macwindow")
                }
                .buttonStyle(IconButtonStyle(size: 24))
                .help("Open the Salvo window")
                .accessibilityLabel("Open the Salvo window")

                // No power symbol here: under a list of machines it would
                // seem to turn them off.
                IconMenu(systemImage: "gearshape", width: 24, height: 24) {
                    Button("Settings…", systemImage: "gearshape") {
                        app.closePanel()
                        app.showSettings()
                    }
                    Button("Check the Setup", systemImage: "heart") { app.open(.health) }
                    Divider()
                    Button("Quit Salvo") { app.quit() }
                        .help("Your machines keep running and still stop themselves when idle.")
                }
                .help("Settings, and Quit")
                .accessibilityLabel("Settings and more")
            }
            .padding(.leading, 20)
            .padding(.trailing, 16)
            .padding(.vertical, 8)
        }
    }

    /// "in December", or "in the last 30 days" from an older CLI.
    static func period(_ cost: CostSummary) -> String {
        cost.month?.name?.nonEmpty.map { "in \($0)" } ?? (cost.month != nil ? "this month" : "in the last 30 days")
    }

    private func costLabel(_ cost: CostSummary?) -> String {
        guard let cost else { return "Show the costs" }
        let total = cost.month?.total ?? cost.total
        let saved = cost.month != nil ? cost.month?.saved : cost.saved
        return "\(Format.money(total, cost.currency)) \(Self.period(cost)), \(Format.money(saved, cost.currency)) saved. Show the costs."
    }
}
