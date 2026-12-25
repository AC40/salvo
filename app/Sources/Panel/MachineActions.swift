import SwiftUI

/// When a running machine will stop, in words.
struct IdleOutlook: Equatable {
    /// The value that leads: "in 12 min", "When idle", "Never".
    var figure: String
    /// One quiet line under it: "at 04:25, if it stays idle".
    var caption: String
    /// The whole of it in one line, for the panel: "Stops at 04:25 · in 3 min".
    /// Nil when no stop is planned; the summary of the CLI then says more.
    var line: String?

    init(_ machine: MachineView, now: Date) {
        let idle = machine.status?.idle
        if machine.existing {
            figure = "Never"
            caption = "Salvo only watches it"
        } else if let keep = idle?.keepUntil.ifSet, keep > now {
            figure = Format.until(keep, from: now).replacingOccurrences(of: "in ", with: "for ")
            caption = "until \(Format.clock(keep))"
            line = "Kept up until \(Format.clock(keep))"
        } else if machine.config?.alwaysOn == true || idle?.policy?.never == true {
            figure = "Never"
            caption = "only you stop it"
        } else if let stop = idle?.stopAt.ifSet {
            figure = Format.until(stop, from: now)
            caption = "at \(Format.clock(stop)), if it stays idle"
            line = "Idle · stops \(Format.until(stop, from: now))"
        } else {
            let minutes = idle?.policy?.minutes ?? machine.config?.idleMinutes ?? 30
            figure = "When idle"
            caption = "after \(minutes) quiet minutes"
        }
    }
}

extension MachineView {
    /// The first sentence of the CLI's summary, without its full stop. The
    /// rest of the summary repeats what the numbers next to it say.
    func headline(state: MachineState) -> String {
        // The machine is ready, and the last look is from before that.
        if state == .running, self.state != .running { return state.word }
        guard let text = summary.nonEmpty else { return state.word }
        // "Off. Last ran on 5 Dec." has its news in the second sentence.
        if state == .off { return text.trimmingSuffix(".") }
        guard let end = text.range(of: ". ") else { return text.trimmingSuffix(".") }
        return String(text[..<end.lowerBound])
    }
}

extension String {
    func trimmingSuffix(_ suffix: String) -> String {
        hasSuffix(suffix) ? String(dropLast(suffix.count)) : self
    }
}

/// "Keep up for 1 hour" and so on: no idle stop for a while.
struct KeepUpItems: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app

    var body: some View {
        Section("Keep \(machine.name) up") {
            Button("For 1 Hour") { keep("1h") }
            Button("For 2 Hours") { keep("2h") }
            Button("For 4 Hours") { keep("4h") }
        }
        if machine.status?.idle?.keepUntil.ifSet != nil {
            Button("Stop When Idle Again") { keep("off") }
        }
    }

    private func keep(_ duration: String) {
        Task { await app.store.keep(machine.name, duration) }
    }
}

/// The answers to "it is working, stop anyway?".
struct RefusalButtons: View {
    let machine: String
    @Environment(AppModel.self) private var app

    var body: some View {
        HStack(spacing: 8) {
            Button("Stop Anyway") { app.store.stop(machine, force: true) }
                .buttonStyle(.salvo(.danger, .small))
            Button("Keep Running") { app.store.stopRefusals[machine] = nil }
                .buttonStyle(.salvo(.quiet, .small))
        }
    }
}

/// Start or Stop: the one primary button of a machine. A server of the
/// user's own has Start when it is off and has a start command, and Connect
/// Again when it is on but does not let Salvo in. It turns off from its menu.
struct PrimaryMachineButton: View {
    let machine: MachineView
    /// In a list: small, and a tinted Start, since every row has one.
    var inList = false
    @Environment(AppModel.self) private var app

    var body: some View {
        let store = app.store
        let state = store.state(of: machine)
        let busy = store.operation(of: machine.name)?.isRunning == true || machine.op != nil
        if machine.existing {
            existingButton(state: state, busy: busy)
        } else {
            machineButton(state: state, busy: busy)
        }
    }

    @ViewBuilder
    private func existingButton(state: MachineState, busy: Bool) -> some View {
        if busy || state.isChanging {
            let title = busyTitle(state: state)
            Button(title) {}
                .buttonStyle(.salvo(.quiet, inList ? .small : .regular))
                .disabled(true)
                .accessibilityLabel("\(machine.name): \(title)")
        } else if state == .off {
            if machine.canStart {
                Button("Start") { app.store.start(machine.name) }
                    .buttonStyle(.salvo(inList ? .tinted : .primary, inList ? .small : .regular))
                    .accessibilityLabel("Start \(machine.name)")
                    .help("Start \(machine.name) with its start command, then connect")
            }
        } else if state != .running {
            Button("Connect Again") { app.store.start(machine.name) }
                .buttonStyle(.salvo(inList ? .tinted : .primary, inList ? .small : .regular))
                .accessibilityLabel("Connect to \(machine.name) again")
                .help("Log in to \(machine.name) again and set up what is missing. Salvo does not start the server.")
        }
    }

    /// What an own server does while it changes: it turns off, it boots after
    /// its start command, or Salvo logs in.
    private func busyTitle(state: MachineState) -> String {
        let operation = app.store.operation(of: machine.name)
        if state == .stopping || operation?.kind == .down { return "Turning Off…" }
        let waking: Set<String> = ["wake", "boot"]
        if let step = operation?.current?.id ?? machine.op?.step, waking.contains(step) { return "Starting…" }
        return "Connecting…"
    }

    @ViewBuilder
    private func machineButton(state: MachineState, busy: Bool) -> some View {
        let store = app.store
        switch state {
        case .starting:
            // Nothing to press while it starts. The row shows the progress.
            Button("Starting…") {}
                .buttonStyle(.salvo(.quiet, inList ? .small : .regular))
                .disabled(true)
                .accessibilityLabel("\(machine.name) is starting")
        case .stopping:
            Button("Stopping…") {}
                .buttonStyle(.salvo(.quiet, inList ? .small : .regular))
                .disabled(true)
                .accessibilityLabel("\(machine.name) is stopping")
        case .unreachable where machine.cutOff == true:
            Button("Go On") { store.start(machine.name) }
                .buttonStyle(.salvo(inList ? .tinted : .primary, inList ? .small : .regular))
                .disabled(busy)
                .accessibilityLabel("Go on with the start of \(machine.name)")
        case .running, .unreachable:
            Button("Stop") { store.stop(machine.name) }
                .buttonStyle(.salvo(.quiet, inList ? .small : .regular))
                .disabled(busy)
                .accessibilityLabel("Stop \(machine.name)")
                .help("Stop \(machine.name) and delete its server. The volume stays.")
        default:
            Button("Start") { store.start(machine.name) }
                .buttonStyle(.salvo(inList ? .tinted : .primary, inList ? .small : .regular))
                .disabled(busy)
                .accessibilityLabel("Start \(machine.name)")
                .help(startHelp)
        }
    }

    private var startHelp: String {
        guard let hourly = machine.hourly else { return "Start \(machine.name)" }
        return "Start \(machine.name) for \(Format.hourly(hourly, machine.currency))"
    }
}

/// The buttons under a failed start or stop. A start that failed because the
/// cloud has no server of the size left offers another size for this start.
struct FailureActions: View {
    let machine: MachineView
    let failure: CLIError
    let kind: OperationProgress.Kind
    @Environment(AppModel.self) private var app

    var body: some View {
        let store = app.store
        HStack(spacing: 8) {
            Button(machine.existing ? "Connect Again" : "Try Again") {
                kind == .down ? store.stop(machine.name) : store.start(machine.name)
            }
            .buttonStyle(.salvo(.quiet, .small))
            if failure.code == .soldOut, kind == .up, !machine.existing {
                Menu("Start With Another Size") {
                    ForEach(store.catalog?.sizes ?? [], id: \.name) { size in
                        if size.name != machine.config?.size {
                            Button("\(size.name.uppercased()) · \(Format.shape(cpus: size.cpus, memGb: size.memGb))") {
                                store.start(machine.name, size: size.name)
                            }
                        }
                    }
                }
                .menuStyle(.button)
                .buttonStyle(.salvo(.quiet, .small))
                .fixedSize()
            }
            Button("Dismiss") { store.dismissOperation(machine.name) }
                .buttonStyle(.salvo(.plain, .small))
        }
    }
}

/// The buttons under a failed small action. When the editor cannot reach the
/// machine because `ssh <machine>` is not set up, one button sets it up and
/// opens the editor.
struct ActionErrorButtons: View {
    let machine: MachineView
    let error: CLIError
    @Environment(AppModel.self) private var app

    var body: some View {
        HStack(spacing: 8) {
            if error.code == .sshNotIncluded {
                Button("Set Up and Open") { app.setUpSSHAndOpenEditor(machine.name) }
                    .buttonStyle(.salvo(.primary, .small))
                    .help("Adds one Include line to ~/.ssh/config, then opens the editor.")
            }
            Button("Dismiss") { app.store.actionErrors[machine.name] = nil }
                .buttonStyle(.salvo(.plain, .small))
        }
    }
}

/// The quick actions of a machine. The panel's menu, the window's toolbar and
/// the sidebar's context menu all show these.
struct MachineMenuItems: View {
    let machine: MachineView
    /// The panel has its own buttons for the window; the window does not need them.
    var showsOpenWindow = true
    @Environment(AppModel.self) private var app

    var body: some View {
        let store = app.store
        let state = store.state(of: machine)
        let running = state == .running
        let busy = store.operation(of: machine.name)?.isRunning == true

        if running {
            ForEach([app.preferences.openWith, app.preferences.otherTarget]) { target in
                Button(app.openTitle(target), systemImage: target.symbol) { app.open(machine.name, with: target) }
            }
            Divider()
        }
        if machine.existing {
            // Salvo never resizes a server of the user's own. It starts it
            // with its start command, and turns it off.
            if !busy, state != .off {
                Button("Connect Again", systemImage: "arrow.clockwise") { store.start(machine.name) }
                    .help("Log in again and set up what is missing")
            }
            if !busy, state == .off, machine.canStart {
                Button("Start", systemImage: "play.circle") { store.start(machine.name) }
                    .help("Start \(machine.name) with its start command")
            }
            if !busy, running {
                Button("Turn Off", systemImage: "power") { store.stop(machine.name) }
                    .help(machine.canStart
                        ? "Turn \(machine.name) off. Salvo can start it again."
                        : "Turn \(machine.name) off. Salvo has no start command for it, so you start it yourself.")
            }
            if !busy { Divider() }
        } else if running {
            Menu("Keep Up", systemImage: "pin") { KeepUpItems(machine: machine) }
            Divider()
        }
        Button("Copy SSH Command", systemImage: "doc.on.doc") { Pasteboard.copy(app.sshCommand(machine)) }
        if let name = machine.tailscaleName ?? machine.status?.network?.tailscaleName {
            Button("Copy Tailscale Name", systemImage: "network") { Pasteboard.copy(name) }
        }
        Divider()
        if !running && !busy && state == .off && !machine.existing {
            Menu("Start Once With", systemImage: "bolt") {
                sizeButtons { size in store.start(machine.name, size: size) }
            }
        }
        if !machine.existing {
            Menu("Size for the Next Start", systemImage: "arrow.up.left.and.arrow.down.right") {
                sizeButtons(current: machine.config?.size) { size in
                    Task { try? await store.change(machine.name, ["size": size]) }
                }
            }
        }
        if !machine.isDefault {
            Button("Make Default", systemImage: "star") { Task { await store.makeDefault(machine.name) } }
        }
        Button("Choose an Icon…", systemImage: "square.grid.2x2") { app.chooseIcon(machine.name) }
        if let operation = store.operation(of: machine.name), operation.kind == .up, operation.isBlocking {
            Divider()
            Button(machine.existing ? "Cancel" : "Cancel the Start", systemImage: "xmark") { store.cancelOperation(machine.name) }
        }
        if !machine.existing, !busy, running || state == .unreachable {
            Divider()
            Button("Stop", systemImage: "stop.circle") { store.stop(machine.name) }
                .help("Stop \(machine.name) and delete its server. The volume stays.")
        }
        if showsOpenWindow {
            Divider()
            Button("Show in Salvo", systemImage: "arrow.up.forward.app") { app.open(.machine(machine.name)) }
        }
    }

    @ViewBuilder
    private func sizeButtons(current: String? = nil, pick: @escaping (String) -> Void) -> some View {
        let offers = app.store.sizes(provider: machine.config?.provider, location: machine.config?.location, arch: machine.config?.arch)?.sizes
        let sizes = app.store.catalog?.sizes ?? []
        ForEach(sizes, id: \.name) { size in
            let offer = offers?.first { $0.name == size.name }
            let price = offer?.hourlyWithTax.map { " · \(Format.hourly($0, offer?.pick?.currency ?? machine.currency))" } ?? ""
            Button {
                pick(size.name)
            } label: {
                let title = "\(size.name.uppercased()) · \(Format.shape(cpus: size.cpus, memGb: size.memGb))\(price)"
                if size.name == current {
                    Label(title, systemImage: "checkmark")
                } else {
                    Text(title)
                }
            }
        }
    }
}
