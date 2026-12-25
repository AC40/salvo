import SwiftUI

/// The steps of a start or stop as a list: what is done, with its detail and
/// time, what runs now, and what went wrong.
struct StepList: View {
    let progress: OperationProgress

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(groups) { group in
                switch group.kind {
                case .single(let step):
                    StepRow(step: step)
                case .imageBuild(let steps):
                    ImageBuildGroup(steps: steps)
                }
            }
            if progress.steps.isEmpty, progress.isRunning {
                HStack(spacing: 10) {
                    ProgressView().controlSize(.small)
                    Text(progress.title + "…")
                        .font(.system(size: 13))
                }
                .padding(.vertical, 6)
            }
            ProgressNotes(progress: progress)
                .padding(.top, 8)
        }
        .animation(.salvo, value: progress.steps.count)
    }

    private struct Group: Identifiable {
        enum Kind {
            case single(OperationProgress.Step)
            case imageBuild([OperationProgress.Step])
        }
        var id: String
        var kind: Kind
    }

    /// The phases of the image build stand together under one heading.
    private var groups: [Group] {
        var result: [Group] = []
        var build: [OperationProgress.Step] = []
        for step in progress.steps {
            if step.isImageBuild {
                build.append(step)
            } else {
                if !build.isEmpty {
                    result.append(Group(id: "image-build", kind: .imageBuild(build)))
                    build = []
                }
                result.append(Group(id: step.id, kind: .single(step)))
            }
        }
        if !build.isEmpty { result.append(Group(id: "image-build", kind: .imageBuild(build))) }
        return result
    }
}

private struct StepRow: View {
    let step: OperationProgress.Step
    var inset = false

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            icon
                .font(.system(size: 13))
                .frame(width: 16, height: 16)
                .alignmentGuide(.firstTextBaseline) { $0[.bottom] - 3 }
            VStack(alignment: .leading, spacing: 1) {
                Text(cli: step.title + (step.state == .running ? "…" : ""))
                    .font(.system(size: 13, weight: step.state == .running ? .medium : .regular))
                    .foregroundStyle(step.state == .skipped ? Color.inkSecondary : Color.ink)
                if let detail = step.detail ?? (step.state == .running ? step.lastLog : nil) {
                    Text(cli: detail)
                        .font(.system(size: 12))
                        .foregroundStyle(step.state == .failed ? Color.textProblem : Color.inkSecondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                }
                if step.state == .failed, let hint = step.hint {
                    Text(cli: hint)
                        .font(.system(size: 12))
                        .foregroundStyle(Color.inkSecondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                }
            }
            Spacer(minLength: 8)
            if step.state == .running {
                Stopwatch(since: step.started)
                    .font(.system(size: 12))
                    .foregroundStyle(Color.inkSecondary)
            } else if let seconds = step.seconds, seconds >= 0.95 {
                Text(Format.duration(seconds))
                    .font(.system(size: 12))
                    .monospacedDigit()
                    .foregroundStyle(Color.inkTertiary)
            }
        }
        .padding(.vertical, 5)
        .padding(.leading, inset ? 26 : 0)
        .transition(.opacity.combined(with: .offset(y: 6)))
        .accessibilityElement(children: .combine)
    }

    @ViewBuilder
    private var icon: some View {
        switch step.state {
        case .running:
            ProgressView().controlSize(.small).scaleEffect(0.8)
        case .done:
            Image(systemName: "checkmark.circle.fill")
                .foregroundStyle(Color.stateRunning)
                .accessibilityLabel("Done")
        case .skipped:
            Image(systemName: "arrow.turn.down.right")
                .font(.system(size: 11, weight: .semibold))
                .foregroundStyle(Color.inkTertiary)
                .accessibilityLabel("Not needed")
        case .failed:
            Image(systemName: "xmark.octagon.fill")
                .foregroundStyle(Color.stateProblem)
                .accessibilityLabel("Failed")
        }
    }
}

/// The first start of an account builds the system image. It takes minutes,
/// so the phases show one by one and the wait feels alive.
private struct ImageBuildGroup: View {
    let steps: [OperationProgress.Step]

    var body: some View {
        let running = steps.contains { $0.state == .running }
        let failed = steps.contains { $0.state == .failed }
        VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .firstTextBaseline, spacing: 10) {
                Group {
                    if failed {
                        Image(systemName: "xmark.octagon.fill").foregroundStyle(Color.stateProblem)
                    } else if running {
                        Image(systemName: "shippingbox.fill").foregroundStyle(Color.stateChanging)
                    } else {
                        Image(systemName: "checkmark.circle.fill").foregroundStyle(Color.stateRunning)
                    }
                }
                .font(.system(size: 13))
                .frame(width: 16, height: 16)
                .alignmentGuide(.firstTextBaseline) { $0[.bottom] - 3 }
                .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: 1) {
                    Text(running ? "Building the system image" : failed ? "The system image was not built" : "Built the system image")
                        .font(.system(size: 13, weight: running ? .medium : .regular))
                }
                Spacer(minLength: 8)
                if running {
                    Stopwatch(since: steps.first?.started)
                        .font(.system(size: 12))
                        .foregroundStyle(Color.inkSecondary)
                } else {
                    let total = steps.compactMap(\.seconds).reduce(0, +)
                    if total >= 0.95 {
                        Text(Format.duration(total))
                            .font(.system(size: 12))
                            .monospacedDigit()
                            .foregroundStyle(Color.inkTertiary)
                    }
                }
            }
            .padding(.vertical, 5)
            ForEach(steps) { step in
                StepRow(step: step, inset: true)
            }
        }
    }
}

/// How far a start or stop is: the marks, the sentence of the current step and
/// a clock. The steps with their details and times open below.
struct ProgressBlock: View {
    let progress: OperationProgress
    /// The setup says these in its title.
    var showsSentence: Bool
    @State private var showsSteps: Bool

    init(progress: OperationProgress, showsSentence: Bool = true, showsSteps: Bool = false) {
        self.progress = progress
        self.showsSentence = showsSentence
        _showsSteps = State(initialValue: showsSteps)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            // Once it is done, the marks in the color of a change say nothing.
            if !progress.succeeded { StepTicks(ticks: progress.ticks, height: 4) }
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                if showsSentence {
                    StepSentence(progress: progress)
                }
                // Without the sentence the button stands in the middle.
                Spacer(minLength: 0)
                Button {
                    withAnimation(.salvo) { showsSteps.toggle() }
                } label: {
                    Label(showsSteps ? "Hide steps" : "Show steps", systemImage: "chevron.down")
                        .labelStyle(DisclosureLabel(open: showsSteps))
                }
                .buttonStyle(.plain)
                .font(.small)
                .foregroundStyle(Color.inkSecondary)
                if !showsSentence { Spacer(minLength: 0) }
            }
            if showsSteps {
                StepList(progress: progress)
                    .transition(.opacity)
            } else if !progress.succeeded || progress.kind != .up {
                ProgressNotes(progress: progress)
            }
        }
        .animation(.salvo, value: progress.notes.count)
    }
}

/// "Starting the server…  0:12"
struct StepSentence: View {
    let progress: OperationProgress

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text(cli: progress.title + (progress.isRunning && (progress.current != nil || progress.steps.isEmpty) ? "…" : ""))
                .font(.content)
                .foregroundStyle(.primary)
                .lineLimit(1)
                .id(progress.title)
                // The old sentence goes at once: two texts never lie on each other.
                .transition(.asymmetric(insertion: .opacity, removal: .identity))
            Stopwatch(since: progress.started, until: progress.finished)
                .font(.content)
                .foregroundStyle(Color.inkSecondary)
        }
        .animation(.easeOut(duration: 0.2), value: progress.title)
    }
}

/// A label whose chevron turns when its part is open.
struct DisclosureLabel: LabelStyle {
    var open: Bool

    func makeBody(configuration: Configuration) -> some View {
        HStack(spacing: 5) {
            configuration.title
            configuration.icon
                .font(.system(size: 9, weight: .semibold))
                .rotationEffect(.degrees(open ? 180 : 0))
        }
        .contentShape(Rectangle())
    }
}

/// What a start says besides its steps: a warning, a note.
private struct ProgressNotes: View {
    let progress: OperationProgress

    var body: some View {
        ForEach(Array(progress.notes.enumerated()), id: \.offset) { _, note in
            Notice(kind: note.isWarning ? .warning : .info, message: note.text, hint: note.hint ?? "", compact: true)
        }
    }
}

/// What still happens on a machine that is ready: its tools install. One
/// quiet line, because nobody has to wait for it.
struct BehindLine: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app

    var body: some View {
        if let text {
            HStack(spacing: 8) {
                ProgressView().controlSize(.small)
                Text(text)
                    .font(.small)
                    .foregroundStyle(Color.inkSecondary)
                    .lineLimit(1)
                    .truncationMode(.tail)
            }
            .help("You can work on \(machine.name) meanwhile.")
            .transition(.opacity)
            .accessibilityElement(children: .combine)
        }
    }

    private var text: String? {
        if let line = machine.installLine { return line + "…" }
        guard app.store.operation(of: machine.name)?.isFinishing == true else { return nil }
        return "Finishing in the background…"
    }
}

/// What a start said besides its steps, and tools that did not install.
struct StartNotices: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app
    @State private var installing = false

    var body: some View {
        let store = app.store
        let notes = store.startNotices[machine.name] ?? []
        ForEach(Array(notes.enumerated()), id: \.offset) { index, note in
            Notice(kind: .warning, message: note.text, hint: note.hint ?? "") {
                HStack(spacing: 8) {
                    if note.canRetry {
                        Button("Try Again") { store.start(machine.name) }
                            .buttonStyle(.salvo(.quiet, .small))
                    }
                    if index == notes.count - 1 {
                        Button("Dismiss") { withAnimation(.salvo) { store.dismissStartNotices(machine.name) } }
                            .buttonStyle(.salvo(note.canRetry ? .plain : .quiet, .small))
                    }
                }
            }
        }
        if let setup = machine.status?.setup, setup.hasFailed {
            Notice(kind: .warning, message: failed(setup), hint: setup.error ?? "") {
                Button(installing ? "Installing…" : "Try Again") { install() }
                    .buttonStyle(.salvo(.quiet, .small))
                    .disabled(installing)
            }
        }
    }

    private func failed(_ setup: SetupInfo) -> String {
        let names = (setup.failed ?? []).map { $0 == "system" ? "The system packages" : app.toolTitle($0) }
        return names.isEmpty ? "The install of the tools was cut off." : "\(ListFormatter.localizedString(byJoining: names)) did not install."
    }

    private func install() {
        installing = true
        Task {
            do {
                _ = try await app.store.cli.tools(machine.name, install: true)
            } catch {
                app.store.actionErrors[machine.name] = CLIError.from(error)
            }
            await app.store.refreshStatus(machine.name)
            installing = false
        }
    }
}

/// The progress of a machine on its page: the app's own start with every
/// step, or the one step that another process reports.
struct MachineProgressCard: View {
    let machine: MachineView
    var showsSteps = false
    @Environment(AppModel.self) private var app

    var body: some View {
        let store = app.store
        if let progress = store.operation(of: machine.name), progress.ready != nil {
            // The machine is ready. What is left is one quiet line.
            EmptyView()
        } else if let progress = store.operation(of: machine.name), progress.isRunning || progress.failed || progress.succeeded {
            Card {
                VStack(alignment: .leading, spacing: 14) {
                    // While it runs, the header of the page says what this is.
                    if !progress.isRunning { Text(heading(progress)).font(.strong) }
                    ProgressBlock(progress: progress, showsSteps: showsSteps || progress.failed)
                    if progress.buildsImage, progress.isRunning {
                        Text("The first start builds the system image, once. It takes about 3 minutes.")
                            .font(.small)
                            .foregroundStyle(Color.inkSecondary)
                    }
                    if let failure = progress.failure {
                        Notice(kind: .error, message: failure.message, hint: failure.hint) {
                            FailureActions(machine: machine, failure: failure, kind: progress.kind)
                        }
                    }
                }
            }
            .transition(.opacity.combined(with: .offset(y: -6)))
        } else if let activity = MachineActivity(machine.op) {
            Card {
                VStack(alignment: .leading, spacing: 14) {
                    Text(activity.kind == .down ? "Stopping \(machine.name)" : machine.existing ? "Connecting to \(machine.name)" : "Starting \(machine.name)")
                        .font(.strong)
                    StepTicks(ticks: activity.ticks, height: 4)
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        Text(cli: activity.title + "…").font(.content)
                        Stopwatch(since: activity.started)
                            .font(.content)
                            .foregroundStyle(Color.inkSecondary)
                        Spacer(minLength: 0)
                        Text("Started outside this app")
                            .font(.small)
                            .foregroundStyle(Color.inkTertiary)
                    }
                }
            }
        }
    }

    private func heading(_ progress: OperationProgress) -> String {
        if progress.existing {
            switch (progress.kind, progress.isRunning, progress.failed) {
            case (.up, true, _): return "Connecting to \(machine.name)"
            case (.up, false, false): return "Connected to \(machine.name)"
            case (.up, false, true): return "Salvo cannot reach \(machine.name)"
            case (.add, true, _): return "Adding \(machine.name)"
            case (.add, false, false): return "\(machine.name) is added"
            case (.add, false, true): return "\(machine.name) was not added"
            case (.remove, _, _): return "Removing \(machine.name) from Salvo"
            case (.down, _, _): return "Stopping \(machine.name)"
            }
        }
        switch (progress.kind, progress.isRunning, progress.failed) {
        case (.up, true, _): return "Starting \(machine.name)"
        case (.up, false, false): return "\(machine.name) is ready"
        case (.up, false, true): return "\(machine.name) did not start"
        case (.down, true, _): return "Stopping \(machine.name)"
        case (.down, false, false): return "\(machine.name) is off"
        case (.down, false, true): return "\(machine.name) did not stop"
        case (.remove, _, _): return "Deleting \(machine.name)"
        case (.add, _, _): return "Adding \(machine.name)"
        }
    }
}
