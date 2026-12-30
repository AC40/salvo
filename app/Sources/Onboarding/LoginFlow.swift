import Observation
import SwiftUI

/// One run of `salvo login <machine> --json`: the logins that are still open,
/// one after the other. See "Login" in docs/CLI-JSON.md.
@MainActor
@Observable
final class LoginSession {
    enum StepState: Equatable {
        case running, done, failed, skipped
        /// It goes on in a terminal window.
        case moved
    }

    struct Step: Identifiable, Equatable {
        var id: Int
        var tool: String
        var title: String
        var help: String
        var output = ""
        var link: URL?
        var state: StepState = .running
        var detail = ""
        /// A yes/no question that the login waits on.
        var question: Question?
        /// The user skipped it, and the CLI has not answered yet.
        var isSkipping = false

        /// A code in the output that the user has to type into the browser,
        /// such as GitHub's "ABCD-1234".
        var code: String? { LoginSession.findCode(in: output) }

        /// True when the login stopped in the middle of a line, as a prompt
        /// does ("Paste code here > "). Then it waits for typed text.
        var waitsForText: Bool {
            guard let last = output.last else { return false }
            return !last.isNewline
        }
    }

    /// A question from the CLI, such as "Use the GitHub login of this Mac?".
    struct Question: Equatable {
        var id: String
        var title: String
        var help: String
        /// What the question is about: the account name for GitHub.
        var detail: String
        /// The things to choose from. Empty for a plain yes or no.
        var options: [LoginOption] = []
        var multiple = false
    }

    let machine: String
    private(set) var steps: [Step] = []
    private(set) var isRunning = false
    private(set) var finished = false
    private(set) var error: CLIError?
    /// The tool states that the command reported at its end.
    private(set) var tools: [ToolState] = []
    /// False when the user asked for one tool only: then there is nothing to
    /// skip to, and Cancel does the same.
    private(set) var canSkip = true

    @ObservationIgnored private var process: LoginProcess?
    @ObservationIgnored private var task: Task<Void, Never>?

    init(machine: String) {
        self.machine = machine
    }

    var current: Step? { steps.last }
    var stillOpen: [ToolState] { tools.filter(\.needsLogin) }

    func start(cli: SalvoCLI, tool: String? = nil, onFinish: (@MainActor () async -> Void)? = nil) {
        guard !isRunning else { return }
        steps = []
        error = nil
        finished = false
        isRunning = true
        canSkip = tool == nil
        let process = cli.login(machine: machine, tool: tool)
        self.process = process
        task = Task { [weak self] in
            do {
                for try await line in process.lines {
                    guard let self else { return }
                    switch line {
                    case .step(let event): self.apply(event)
                    case .finished(let result): self.tools = result.tools ?? []
                    }
                }
            } catch {
                let failure = CLIError.from(error)
                if !failure.isCancellation { self?.error = failure }
            }
            guard let self else { return }
            self.isRunning = false
            // A step that never got its end counts as failed.
            for index in self.steps.indices where self.steps[index].state == .running {
                self.steps[index].state = .failed
            }
            // The caller reads the new tool states before the run counts as over.
            await onFinish?()
            self.finished = true
        }
    }

    func apply(_ event: LoginEvent) {
        switch event.kind {
        case .start:
            steps.append(Step(
                id: steps.count,
                tool: event.tool ?? "",
                title: event.title?.nonEmpty ?? "Sign in",
                help: event.help ?? ""
            ))
        case .output:
            guard let index = index(for: event.tool) else { return }
            steps[index].output += Self.clean(event.text ?? "")
            // Keep the view small: the last part is what matters.
            if steps[index].output.count > 8000 {
                steps[index].output = String(steps[index].output.suffix(6000))
            }
        case .link:
            guard let index = index(for: event.tool), let text = event.url, let url = Self.safeLink(text) else { return }
            steps[index].link = url
        case .ask:
            guard let index = index(for: event.tool) else { return }
            steps[index].question = Question(
                id: event.id ?? "",
                title: event.title?.nonEmpty ?? "Go on?",
                help: event.help ?? "",
                detail: event.detail ?? "",
                options: event.options ?? [],
                multiple: event.multiple ?? false
            )
        case .done, .failed, .skipped, .moved:
            let state: StepState = event.kind == .done ? .done : event.kind == .failed ? .failed : event.kind == .moved ? .moved : .skipped
            // Only the running step of the same tool ends here. A skipped
            // login never started, so it gets its own entry.
            if let index = steps.lastIndex(where: { $0.tool == (event.tool ?? "") && $0.state == .running }) {
                steps[index].state = state
                steps[index].detail = event.detail ?? ""
            } else {
                // A skipped login has no start line.
                steps.append(Step(
                    id: steps.count,
                    tool: event.tool ?? "",
                    title: event.title?.nonEmpty ?? (event.tool ?? "Sign in"),
                    help: "",
                    state: state,
                    detail: event.detail ?? ""
                ))
            }
        default:
            break
        }
    }

    /// Shows the given steps as a login that runs. For previews and snapshots.
    func preview(_ events: [LoginEvent]) {
        isRunning = true
        finished = false
        for event in events { apply(event) }
    }

    private func index(for tool: String?) -> Int? {
        steps.lastIndex { $0.tool == (tool ?? "") && $0.state == .running } ?? steps.indices.last
    }

    /// Sends one line to the login, as if the user typed it in a terminal.
    func send(_ line: String) {
        process?.send(line)
    }

    /// Answers the question that the current login waits on: no, or yes with
    /// the chosen options. A question without options takes a plain yes.
    func answer(_ yes: Bool, chosen: [String] = []) {
        guard let index = steps.lastIndex(where: { $0.question != nil }) else { return }
        steps[index].question = nil
        if !yes {
            process?.send("no")
        } else if chosen.isEmpty {
            process?.send("yes")
        } else {
            process?.send(chosen.joined(separator: ","))
        }
    }

    /// Leaves the current login open and goes on to the next one. The line
    /// names the tool, so that it cannot skip the next login when it is late.
    func skip() {
        guard let index = steps.indices.last, steps[index].state == .running, !steps[index].isSkipping else { return }
        steps[index].isSkipping = true
        process?.send("salvo:skip \(steps[index].tool)")
    }

    func cancel() {
        task?.cancel()
        process?.cancel()
        isRunning = false
    }

    /// Takes out the escape sequences that color a terminal, and the
    /// carriage returns.
    nonisolated static func clean(_ text: String) -> String {
        var result = ""
        var iterator = text.unicodeScalars.makeIterator()
        while let scalar = iterator.next() {
            if scalar == "\u{1B}" {
                guard let next = iterator.next() else { break }
                if next == "[" {
                    // CSI: parameters, then one final letter.
                    while let part = iterator.next() {
                        if (0x40...0x7E).contains(part.value) { break }
                    }
                } else if next == "]" {
                    // OSC: until BEL or ESC \.
                    while let part = iterator.next() {
                        if part == "\u{07}" { break }
                        if part == "\u{1B}" {
                            _ = iterator.next()
                            break
                        }
                    }
                }
                continue
            }
            if scalar == "\r" { continue }
            result.unicodeScalars.append(scalar)
        }
        return result
    }

    /// The link when the app may open it: a web page, or the T3 Code app. The
    /// text comes from a server. A file: or smb: link would make this Mac open
    /// a program that the server chose.
    nonisolated static func safeLink(_ text: String) -> URL? {
        guard let url = URL(string: text), let scheme = url.scheme?.lowercased() else { return nil }
        if scheme == "https" { return url.host()?.isEmpty == false ? url : nil }
        return scheme == "t3code" ? url : nil
    }

    /// A device code such as "ABCD-1234" or "WDJB-MJHT".
    nonisolated static func findCode(in text: String) -> String? {
        let pattern = /\b[A-Z0-9]{4}-[A-Z0-9]{4,6}\b/
        return text.matches(of: pattern).last.map { String($0.output) }
    }
}

/// The logins of a machine, one at a time: what to do now, large, and what is
/// done above it. The output of the login is there on demand.
struct LoginFlowView: View {
    let session: LoginSession
    @Environment(AppModel.self) private var app
    @State private var input = ""
    /// The user wants to see what the login prints, and may answer it.
    @State private var showsOutput = false
    @FocusState private var inputFocused: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: Space.l) {
            if session.steps.isEmpty {
                if let error = session.error {
                    Notice(error)
                } else if session.finished {
                    Text("Everything on \(session.machine) is signed in.").font(.content)
                } else {
                    Working("Looking for open sign-ins…")
                }
            } else {
                if session.steps.count > 1 || !session.isRunning {
                    VStack(alignment: .leading, spacing: 8) {
                        ForEach(session.steps.dropLast(session.isRunning ? 1 : 0)) { step in
                            FinishedLoginRow(step: step)
                        }
                    }
                }
                if session.isRunning, let step = session.current, step.state == .running {
                    currentStep(step)
                }
                if let error = session.error {
                    Notice(error)
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .animation(.salvo, value: session.steps.count)
    }

    private func currentStep(_ step: LoginSession.Step) -> some View {
        VStack(alignment: .leading, spacing: Space.l) {
            HStack(alignment: .top, spacing: Space.m) {
                BrandMark(id: step.tool, size: 28)
                    .padding(.top, 1)
                VStack(alignment: .leading, spacing: 3) {
                    Text(step.question?.title ?? step.title)
                        .font(.sheetTitle)
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityAddTraits(.isHeader)
                    if let help = Self.help(for: step) {
                        Text(cli: help)
                            .font(.content)
                            .foregroundStyle(Color.inkSecondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                // The question about a terminal has its own "Skip for Now".
                if session.canSkip, step.question?.id != "terminal" {
                    Spacer(minLength: 0)
                    Button(step.isSkipping ? "Skipping…" : "Skip") { session.skip() }
                        .buttonStyle(.salvo(.quiet, .small))
                        .disabled(step.isSkipping)
                        .help("Leave this sign-in open and go on to the next one")
                        .accessibilityLabel("Skip \(app.toolTitle(step.tool))")
                }
            }
            if let question = step.question {
                QuestionAnswers(question: question) { yes, chosen in
                    // The CLI cannot open a window: the app does it, then says yes.
                    if yes, question.id == "terminal" {
                        app.openLoginInTerminal(session.machine, tool: step.tool)
                    }
                    session.answer(yes, chosen: chosen)
                }
                .transition(.opacity)
            } else {
                signIn(step)
            }
        }
        .id(step.id)
        .transition(.opacity)
        .animation(.salvo, value: step.question)
    }

    @ViewBuilder
    private func signIn(_ step: LoginSession.Step) -> some View {
        let code = step.code
        if let code {
            Card {
                HStack(spacing: Space.m) {
                    Text(code)
                        .font(.system(size: 26, weight: .semibold, design: .monospaced))
                        .textSelection(.enabled)
                        .accessibilityLabel("Your code: \(code.map(String.init).joined(separator: " "))")
                    Spacer(minLength: 0)
                    CopyCodeButton(code: code)
                }
            }
            .transition(.opacity)
        }

        if let link = step.link {
            HStack(spacing: 8) {
                Button(code == nil ? "Open the Sign-In Page" : "Copy Code and Open Page") {
                    if let code { Pasteboard.copy(code) }
                    NSWorkspace.shared.open(link)
                }
                .buttonStyle(.salvo())
                .help("Salvo opened the page in your browser already.")
                Button("Copy Link") { Pasteboard.copy(link.absoluteString) }
                    .buttonStyle(.salvo(.quiet))
            }
        }

        // The field shows when the sign-in waits at a prompt. Most sign-ins
        // need the browser only, and a field asks for text that nobody wants.
        if step.waitsForText || showsOutput {
            VStack(alignment: .leading, spacing: 8) {
                if showsOutput || step.link == nil { LoginOutput(text: step.output) }
                HStack(spacing: 8) {
                    TextField(step.waitsForText ? Self.prompt(in: step.output) : "Answer the sign-in", text: $input)
                        .focused($inputFocused)
                        .salvoField(mono: true)
                        .onSubmit(send)
                        .accessibilityLabel("Answer to the sign-in")
                    Button("Send", action: send)
                        .buttonStyle(.salvo(.quiet))
                }
            }
            .onAppear { inputFocused = true }
        }
        HStack(spacing: 8) {
            if !step.waitsForText {
                Working(step.link == nil ? "Working…" : "Waiting for your browser…")
            }
            Spacer(minLength: 0)
            Button {
                withAnimation(.salvo) { showsOutput.toggle() }
            } label: {
                Label(showsOutput ? "Hide details" : "Details", systemImage: "chevron.down")
                    .labelStyle(DisclosureLabel(open: showsOutput))
            }
            .buttonStyle(.plain)
            .font(.small)
            .foregroundStyle(Color.inkSecondary)
            .help("What the sign-in prints, and a field to answer it")
        }
    }

    /// What to do now. With a code on the screen the CLI's words about a
    /// terminal would send the user the wrong way.
    static func help(for step: LoginSession.Step) -> String? {
        if let question = step.question { return question.help.nonEmpty }
        if step.waitsForText { return "Approve in the browser, then paste the code from there." }
        if step.code != nil { return "Enter this code in the browser." }
        return step.help.nonEmpty
    }

    /// "Paste code here if prompted > " becomes "Paste code here if prompted".
    static func prompt(in output: String) -> String {
        let line = output.split(separator: "\n").last.map(String.init) ?? ""
        return line.trimmingCharacters(in: CharacterSet(charactersIn: " >:?")).nonEmpty ?? "Answer the sign-in"
    }

    private func send() {
        session.send(input)
        input = ""
    }
}

/// The answers to a question of a login. When it has more than one option,
/// each is a row to choose: the GitHub logins of this Mac.
private struct QuestionAnswers: View {
    var question: LoginSession.Question
    var answer: (_ yes: Bool, _ chosen: [String]) -> Void
    @State private var chosen: Set<String> = []

    private var usable: [LoginOption] { question.options.filter { $0.disabled != true } }
    private var isList: Bool { question.options.count > 1 }

    var body: some View {
        VStack(alignment: .leading, spacing: Space.l) {
            if isList {
                CardList {
                    ForEach(question.options) { option in
                        OptionRow(option: option, isOn: binding(option))
                    }
                }
            } else if question.id != "terminal", let name = usable.first?.label ?? question.detail.nonEmpty {
                Card(padding: 14) {
                    Text(name).font(.code).textSelection(.enabled)
                }
            }
            HStack(spacing: 8) {
                Button(yes) { answer(true, usable.map(\.id).filter(chosen.contains)) }
                    .buttonStyle(.salvo())
                    .keyboardShortcut(.defaultAction)
                    .disabled(!usable.isEmpty && chosen.isEmpty)
                Button(no) { answer(false, []) }
                    .buttonStyle(.salvo(.quiet))
            }
        }
        .onAppear {
            // Several: what the CLI marked. One only: the first that works.
            let start = question.multiple ? usable.filter { $0.selected == true } : Array(usable.prefix(1))
            chosen = Set(start.map(\.id))
        }
    }

    private func binding(_ option: LoginOption) -> Binding<Bool> {
        Binding {
            chosen.contains(option.id)
        } set: { isOn in
            if !question.multiple { chosen = [] }
            if isOn { chosen.insert(option.id) } else { chosen.remove(option.id) }
        }
    }

    private var yes: String {
        if question.id == "terminal" { return "Open a Terminal" }
        if question.id == "tailscale-join" { return "Let It Join" }
        guard question.id == "github-copy" else { return "Yes" }
        guard isList else { return "Use This Login" }
        return chosen.count == 1 ? "Use This Login" : "Use These \(chosen.count) Logins"
    }

    private var no: String {
        switch question.id {
        case "github-copy": return "Use Another Account"
        case "terminal": return "Skip for Now"
        case "tailscale-join": return "Not Now"
        default: return "No"
        }
    }
}

/// One option of a question: a name, a note, and whether it is chosen.
private struct OptionRow: View {
    var option: LoginOption
    @Binding var isOn: Bool

    var body: some View {
        let disabled = option.disabled == true
        Button { isOn.toggle() } label: {
            Row(option.label, detail: option.detail?.nonEmpty) {
                if !disabled { ChoiceMark(isOn: isOn) }
            }
            .opacity(disabled ? 0.6 : 1)
        }
        .buttonStyle(RowButtonStyle())
        .disabled(disabled)
        .accessibilityLabel([option.label, option.detail ?? ""].filter { !$0.isEmpty }.joined(separator: ", "))
        .accessibilityAddTraits(isOn ? [.isSelected, .isToggle] : .isToggle)
    }
}

/// What the login printed, in a small monospaced view that follows the end.
private struct LoginOutput: View {
    var text: String

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView {
                Text(text.isEmpty ? "Waiting for the sign-in to say something…" : text)
                    .font(.code)
                    .foregroundStyle(text.isEmpty ? Color.inkSecondary : Color.ink)
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(10)
                Color.clear.frame(height: 1).id("end")
            }
            .frame(height: 96)
            .background(Color.control, in: RoundedRectangle(cornerRadius: Metrics.controlCorner, style: .continuous))
            .onChange(of: text) { proxy.scrollTo("end", anchor: .bottom) }
            .accessibilityLabel("Output of the sign-in")
            .accessibilityValue(text)
        }
    }
}

private struct CopyCodeButton: View {
    var code: String
    @State private var copied = false

    var body: some View {
        Button {
            Pasteboard.copy(code)
            copied = true
            Task {
                try? await Task.sleep(for: .seconds(1.6))
                copied = false
            }
        } label: {
            Label(copied ? "Copied" : "Copy", systemImage: copied ? "checkmark" : "square.on.square")
                .contentTransition(.symbolEffect(.replace))
        }
        .buttonStyle(.salvo(.quiet))
    }
}

private struct FinishedLoginRow: View {
    let step: LoginSession.Step
    @Environment(AppModel.self) private var app

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            Group {
                switch step.state {
                case .done:
                    Image(systemName: "checkmark.circle.fill").foregroundStyle(Color.stateRunning)
                case .failed:
                    Image(systemName: "xmark.octagon.fill").foregroundStyle(Color.stateProblem)
                case .skipped:
                    Image(systemName: "arrow.turn.down.right").foregroundStyle(Color.inkSecondary)
                case .moved:
                    Image(systemName: "apple.terminal").foregroundStyle(Color.inkSecondary)
                case .running:
                    Image(systemName: "circle.dotted").foregroundStyle(Color.inkSecondary)
                }
            }
            .frame(width: 16)
            .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 1) {
                Text(headline)
                    .font(.strong)
                let detail = step.detail.nonEmpty ?? (step.state == .failed ? lastLine : nil)
                if let detail {
                    Text(cli: detail)
                        .font(.system(size: 12))
                        .foregroundStyle(Color.inkSecondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                }
            }
            Spacer(minLength: 0)
        }
        .accessibilityElement(children: .combine)
    }

    private var headline: String {
        let name = app.toolTitle(step.tool)
        switch step.state {
        case .done: return "\(name) is signed in"
        case .failed: return "\(name) is not signed in"
        case .skipped: return "\(name) was skipped"
        case .moved: return "\(name) goes on in the terminal"
        case .running: return step.title
        }
    }

    private var lastLine: String? {
        step.output.split(separator: "\n").last.map { String($0).trimmingCharacters(in: .whitespaces) }?.nonEmpty
    }
}

/// The sign-in sheet of the main window.
struct LoginSheet: View {
    let machine: String
    /// Only this tool, or nil for all open sign-ins.
    var tool: String?
    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss
    @State private var session: LoginSession?

    var body: some View {
        VStack(alignment: .leading, spacing: Space.xl) {
            if let session {
                LoginFlowView(session: session)
            }
            HStack(spacing: 8) {
                Text(message)
                    .font(.small)
                    .foregroundStyle(Color.inkSecondary)
                Spacer(minLength: 0)
                if session?.finished == true {
                    Button("Done") { dismiss() }
                        .buttonStyle(.salvo())
                        .keyboardShortcut(.defaultAction)
                } else {
                    Button("Cancel") {
                        session?.cancel()
                        dismiss()
                    }
                    .buttonStyle(.salvo(.quiet))
                    .keyboardShortcut(.cancelAction)
                }
            }
        }
        .padding(Space.xl)
        .salvoGround(.dialog)
        .frame(width: 480)
        .frame(minHeight: 160)
        .fixedSize(horizontal: false, vertical: true)
        .animation(.salvo, value: session?.steps.count)
        .onAppear {
            let session = LoginSession(machine: machine)
            self.session = session
            session.start(cli: app.store.cli, tool: tool) {
                await app.store.refreshStatus(machine)
            }
        }
        .onDisappear { session?.cancel() }
    }

    private var message: String {
        guard let session, session.finished, session.error == nil, !session.steps.isEmpty else { return "You do this once for \(machine)." }
        return session.stillOpen.isEmpty ? "Everything on \(machine) is signed in." : "You can try the open ones again later."
    }
}
