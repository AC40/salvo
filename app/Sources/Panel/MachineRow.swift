import SwiftUI

/// One machine in the menu bar panel. A running machine has two lines under
/// its name: what happens on it, and what it costs with its load. A machine
/// that is off has one. Everything else is a click away in the window.
struct MachineRow: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app
    @State private var hovering = false

    private var store: Store { app.store }
    private var selected: Bool { app.panelSelection == machine.name }

    var body: some View {
        let state = store.state(of: machine)
        let activity = store.activity(of: machine)
        let changing = activity?.isRunning == true

        HStack(alignment: .top, spacing: 11) {
            MachineMark(state: activity?.failure != nil ? .error : state, progress: changing ? fraction(activity) : nil, size: 20, icon: app.preferences.machineIcons[machine.name])
                .padding(.top, 2)
            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 4) {
                    Text(machine.name)
                        .font(.system(size: 13.5, weight: .semibold))
                        .lineLimit(1)
                        .truncationMode(.middle)
                    Spacer(minLength: 6)
                    trailing(state: state, activity: activity)
                }
                .frame(height: 24)

                if let activity, activity.isRunning || activity.succeeded {
                    progress(activity)
                } else if state == .running {
                    RunningLines(machine: machine)
                } else if activity?.failure == nil, !state.needsAttention {
                    Text(cli: machine.headline(state: state))
                        .font(.small)
                        .foregroundStyle(machine.alarm == true ? Color.textProblem : Color.inkSecondary)
                        .lineLimit(2)
                        .fixedSize(horizontal: false, vertical: true)
                }
                message(state: state, activity: activity)
            }
        }
        .padding(.horizontal, 12)
        .padding(.top, 8)
        .padding(.bottom, 10)
        .background(Color.primary.opacity(hovering || selected ? 0.05 : 0), in: RoundedRectangle(cornerRadius: Metrics.rowCorner, style: .continuous))
        .overlay(
            // The row that the arrow keys chose. Return presses its button.
            RoundedRectangle(cornerRadius: Metrics.rowCorner, style: .continuous)
                .strokeBorder(Color.salvoAccent.opacity(selected ? 0.75 : 0), lineWidth: 1.5)
        )
        .animation(.quick, value: selected)
        .contentShape(RoundedRectangle(cornerRadius: Metrics.rowCorner, style: .continuous))
        .onHover { hovering = $0 }
        // A click on the row, outside its buttons, shows the machine in the window.
        .onTapGesture { app.open(.machine(machine.name)) }
        .contextMenu { MachineMenuItems(machine: machine) }
        .animation(.salvo, value: state)
        .animation(.salvo, value: activity?.isRunning)
        .accessibilityElement(children: .contain)
        .accessibilityLabel("\(machine.name), \(state.word)")
        .accessibilityAddTraits(selected ? [.isSelected] : [])
    }

    private func fraction(_ activity: MachineActivity?) -> Double? {
        guard let activity, !activity.ticks.isEmpty else { return nil }
        let done = activity.ticks.filter { $0 == .done }.count
        return (Double(done) + 0.5) / Double(activity.ticks.count)
    }

    @ViewBuilder
    private func trailing(state: MachineState, activity: MachineActivity?) -> some View {
        if let activity, activity.isRunning {
            Stopwatch(since: activity.started)
                .font(.small)
                .foregroundStyle(Color.inkSecondary)
                .accessibilityLabel("Time so far")
        } else if state == .running {
            // Stop is in the menu: the machine stops itself when idle.
            let target = app.preferences.openWith
            Button {
                app.openMachine(machine.name)
            } label: {
                Image(systemName: target.symbol)
            }
            .buttonStyle(IconButtonStyle(size: 24))
            .help("\(app.openTitle(target)): \(machine.name)")
            .accessibilityLabel("\(app.openTitle(target)): \(machine.name)")
        } else if activity?.failure == nil, state != .unreachable || machine.existing || machine.cutOff == true {
            PrimaryMachineButton(machine: machine, inList: true)
        }
        IconMenu(systemImage: "ellipsis", width: 24, height: 24) {
            MachineMenuItems(machine: machine)
        }
        .help("More actions for \(machine.name)")
        .accessibilityLabel("More actions for \(machine.name)")
        .padding(.trailing, -4)
    }

    /// What needs the user takes the place of the gray line: red or amber
    /// words and the buttons that answer them, no box. The most pressing first.
    @ViewBuilder
    private func message(state: MachineState, activity: MachineActivity?) -> some View {
        if let failure = activity?.failure, activity?.isRunning == false {
            RowMessage(text: failure.message, hint: failure.hint) {
                FailureActions(machine: machine, failure: failure, kind: activity?.kind ?? .up)
            }
        } else if let refusal = store.stopRefusals[machine.name] {
            RowMessage(text: refusal.message, color: .textChanging) {
                RefusalButtons(machine: machine.name)
            }
        } else if let error = store.actionErrors[machine.name] {
            RowMessage(text: error.message, hint: error.code == .sshNotIncluded ? "" : error.hint) {
                ActionErrorButtons(machine: machine, error: error)
            }
        } else if state == .running, let note = store.startNotices[machine.name]?.first {
            RowMessage(text: note.text, color: .textChanging) {
                HStack(spacing: 8) {
                    if note.canRetry {
                        Button("Try Again") { store.start(machine.name) }.buttonStyle(.salvo(.quiet, .small))
                    }
                    Button("Dismiss") { store.dismissStartNotices(machine.name) }.buttonStyle(.salvo(note.canRetry ? .plain : .quiet, .small))
                }
            }
        } else if state.needsAttention {
            RowMessage(text: machine.error ?? machine.headline(state: state), hint: machine.hint ?? "") { EmptyView() }
        }
    }

    private func progress(_ activity: MachineActivity) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Text(cli: activity.title + (activity.isRunning && activity.stepIsRunning ? "…" : ""))
                    .foregroundStyle(activity.succeeded ? AnyShapeStyle(Color.textRunning) : AnyShapeStyle(Color.inkSecondary))
                    .lineLimit(1)
                    .id(activity.title)
                    .transition(.asymmetric(insertion: .opacity.combined(with: .offset(y: 4)), removal: .opacity))
                if activity.succeeded, let started = activity.started, let finished = activity.finished {
                    Text("in \(Format.duration(finished.timeIntervalSince(started)))")
                        .foregroundStyle(Color.inkSecondary)
                }
            }
            .font(.small)
            .animation(.easeOut(duration: 0.2), value: activity.title)
            if !activity.ticks.isEmpty {
                StepTicks(ticks: activity.ticks)
                    .padding(.trailing, 2)
            }
        }
        .help(activity.buildsImage ? "The first start builds the system image, once. It takes about 3 minutes." : "")
    }
}

private struct RowMessage<Actions: View>: View {
    var text: String
    var hint = ""
    var color: Color = .textProblem
    @ViewBuilder var actions: Actions

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(cli: text)
                .font(.system(size: 12, weight: .medium))
                .foregroundStyle(color)
            if !hint.isEmpty {
                Text(cli: hint, codeSize: 11.5)
                    .font(.small)
                    .foregroundStyle(Color.inkSecondary)
            }
            actions.padding(.top, 5)
        }
        .fixedSize(horizontal: false, vertical: true)
        .padding(.top, 2)
        .padding(.trailing, 4)
        .accessibilityElement(children: .contain)
    }
}

/// The two lines of a machine that runs: what happens on it (or what needs
/// the user), then its cost and its load.
private struct RunningLines: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app

    var body: some View {
        let history = (machine.status?.history ?? []).compactMap(\.cpu)
        let cpu = machine.status?.system?.cpuPercent ?? history.last
        Ticking(every: 15) { now in
            VStack(alignment: .leading, spacing: 4) {
                BrokenServices(machine: machine)
                if machine.activeAgents.isEmpty {
                    Text(machine.installLine ?? IdleOutlook(machine, now: now).line ?? machine.headline(state: .running))
                        .font(.small)
                        .monospacedDigit()
                        .foregroundStyle(Color.inkSecondary)
                        .lineLimit(1)
                        .help(machine.summary)
                } else {
                    // One line, however many agents work: the rest is in a
                    // card that shows while the pointer is on the line.
                    AgentsLine(machine: machine)
                }
                HStack(spacing: 8) {
                    Text(money(now))
                        .font(.small)
                        .monospacedDigit()
                        .foregroundStyle(Color.inkSecondary)
                        .lineLimit(1)
                    Spacer(minLength: 4)
                    if history.count > 1 || cpu != nil {
                        HStack(spacing: 6) {
                            Sparkline(values: history, color: .stateRunning)
                                .frame(width: 56, height: 14)
                            Text(Format.percent(cpu))
                                .font(.caption)
                                .monospacedDigit()
                                .foregroundStyle(Color.inkSecondary)
                                .frame(minWidth: 28, alignment: .trailing)
                        }
                        .help("Processors, the last hour")
                        .accessibilityElement()
                        .accessibilityLabel("Processors \(Format.percent(cpu)) busy")
                    }
                }
                logins
            }
        }
    }

    /// "€ 0.84 so far", or for a server of the user's own where it
    /// is and how long it is up.
    private func money(_ now: Date) -> String {
        if machine.existing {
            let up = machine.bootedAt.map { "up \(Format.uptime(now.timeIntervalSince($0)))" }
            return [machine.providerTitle?.nonEmpty, up].compactMap { $0 }.joined(separator: " · ")
        }
        let billing = machine.status?.billing
        return "\(Format.money((billing?.cost ?? 0) * app.store.taxFactor, billing?.currency ?? machine.currency)) so far"
    }

    @ViewBuilder
    private var logins: some View {
        let open = machine.openLogins
        if !open.isEmpty {
            HStack(spacing: 6) {
                let names = open.map { app.toolTitle($0.id) }
                Text(names.count == 1 ? "\(names[0]) needs a sign-in" : "\(names.count) tools need a sign-in")
                    .font(.small)
                    .help(names.joined(separator: ", "))
                    .foregroundStyle(Color.textChanging)
                    .lineLimit(1)
                    .truncationMode(.tail)
                Spacer(minLength: 0)
                Button("Sign In") { app.signIn(machine.name) }
                    .buttonStyle(.salvo(.tinted, .small))
            }
            .padding(.top, 3)
        }
    }
}
