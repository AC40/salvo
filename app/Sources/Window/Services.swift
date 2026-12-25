import SwiftUI

/// The services that Salvo watches on a machine: what each one does, a plus
/// to watch another one, and the switch for the alerts.
struct ServicesSection: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app
    @State private var choosing = false
    @State private var error: CLIError?

    var body: some View {
        let services = machine.services ?? []
        let running = app.store.state(of: machine) == .running
        PageSection(title: "Services", detail: detail(services)) {
            CardList(inset: Row<EmptyView, EmptyView>.textInset) {
                ForEach(services) { service in
                    ServiceRow(service: service) { unwatch(service) }
                }
                Row(title: "Alerts", detail: services.isEmpty ? "When \(machine.name) goes down" : "When \(machine.name) or one of these goes down") {
                    Image(systemName: "bell.fill")
                        .font(.system(size: 13))
                        .foregroundStyle(Color.inkTertiary)
                        .accessibilityHidden(true)
                } trailing: {
                    RowSwitch(label: "Alerts for \(machine.name)", isOn: Binding(
                        get: { machine.config?.alerts ?? false },
                        set: { on in run { _ = try await app.store.change(machine.name, ["alerts": on ? "on" : "off"]) } }
                    ))
                }
            }
            if let error {
                Notice(error, compact: true)
            }
        } accessory: {
            Button { choosing = true } label: {
                Label("Watch a Service", systemImage: "plus")
            }
            .buttonStyle(.salvo(.quiet, .small))
            .disabled(!running)
            .help(running ? "Watch a service of \(machine.name)" : "\(machine.name) must be on, so that Salvo can see its services")
            .popover(isPresented: $choosing, arrowEdge: .bottom) {
                ServicePicker(machine: machine)
                    .environment(app)
            }
        }
    }

    private func detail(_ services: [WatchedService]) -> String? {
        let broken = services.filter(\.isBroken).count
        return broken > 0 ? "\(broken) down" : nil
    }

    private func unwatch(_ service: WatchedService) {
        run { try await app.store.watchService(machine.name, service.id, on: false) }
    }

    private func run(_ work: @escaping () async throws -> Void) {
        Task {
            do {
                try await work()
                error = nil
            } catch let failure {
                error = CLIError.from(failure)
            }
        }
    }
}

private struct ServiceRow: View {
    let service: WatchedService
    var remove: () -> Void
    @State private var hovering = false

    var body: some View {
        Ticking(every: 30) { now in
            Row(title: service.name, detail: service.isBroken ? nil : service.about) {
                BrandMark(id: service.brand, size: 18, quiet: service.state != .up)
            } trailing: {
                HStack(spacing: 6) {
                    Text(status(now))
                        .font(.small)
                        .monospacedDigit()
                        .foregroundStyle(color)
                        .lineLimit(1)
                    // It takes no room until the pointer is on the row.
                    Button(action: remove) { Image(systemName: "xmark") }
                        .buttonStyle(IconButtonStyle(size: 20))
                        .frame(width: hovering ? 20 : 0)
                        .opacity(hovering ? 1 : 0)
                        .help("Stop watching \(service.name)")
                        .accessibilityLabel("Stop watching \(service.name)")
                }
            }
        }
        .contentShape(Rectangle())
        .onHover { hovering = $0 }
        .accessibilityElement(children: .contain)
    }

    private var color: Color {
        if service.isBroken { return .textProblem }
        return service.state == .starting ? .textChanging : .inkSecondary
    }

    private func status(_ now: Date) -> String {
        switch service.state {
        case .up:
            return service.since.ifSet.map { "up \(Format.uptime(now.timeIntervalSince($0)))" } ?? "up"
        case .starting: return "starting"
        case .down, .missing:
            let what = service.detail?.nonEmpty ?? "down"
            return service.since.ifSet.map { "\(what), \(Format.ago($0, from: now))" } ?? what
        default: return "not known"
        }
    }
}

/// The services that the server has, to choose from. A click on one watches
/// it, a second click stops that.
struct ServicePicker: View {
    let machine: MachineView
    /// Set for pictures; otherwise the picker asks the server.
    var preset: [WatchedService]?
    @Environment(AppModel.self) private var app
    @State private var available: [WatchedService]?
    @State private var search = ""
    @State private var changing: Set<String> = []
    @State private var error: CLIError?

    var body: some View {
        let watched = Set((app.store.machine(machine.name) ?? machine).config?.services ?? [])
        VStack(alignment: .leading, spacing: 10) {
            TextField("Find a service on \(machine.name)", text: $search)
                .salvoField()
            if let error {
                Notice(error, compact: true)
            }
            if let services = available ?? preset {
                ScrollView {
                    VStack(spacing: 0) {
                        ForEach(shown(services)) { service in
                            Button { toggle(service, on: !watched.contains(service.id)) } label: {
                                row(service, watched: watched.contains(service.id))
                            }
                            .buttonStyle(ServicePickerRowStyle())
                            .disabled(changing.contains(service.id))
                            .accessibilityAddTraits(watched.contains(service.id) ? .isSelected : [])
                        }
                        if shown(services).isEmpty {
                            Text("No service with that name.")
                                .font(.system(size: 12))
                                .foregroundStyle(Color.inkSecondary)
                                .padding(.vertical, 12)
                        }
                    }
                }
                .scrollBounceBehavior(.basedOnSize)
            } else if error == nil {
                Working("Asking \(machine.name) what it runs…")
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
            Spacer(minLength: 0)
        }
        .padding(12)
        .frame(width: 340, height: 340)
        .foregroundStyle(Color.ink)
        .task {
            guard preset == nil else { return }
            do {
                available = try await app.store.cli.availableServices(machine.name)
            } catch {
                self.error = CLIError.from(error)
            }
        }
    }

    private func shown(_ services: [WatchedService]) -> [WatchedService] {
        let word = search.trimmingCharacters(in: .whitespaces)
        guard !word.isEmpty else { return services }
        return services.filter { [$0.id, $0.name, $0.about ?? ""].contains { $0.localizedCaseInsensitiveContains(word) } }
    }

    private func row(_ service: WatchedService, watched: Bool) -> some View {
        HStack(spacing: 10) {
            BrandMark(id: service.brand, size: 15, quiet: service.state != .up)
            VStack(alignment: .leading, spacing: 1) {
                Text(service.name)
                    .font(.system(size: 13, weight: .medium))
                if let about = service.about?.nonEmpty {
                    Text(about)
                        .font(.system(size: 11.5))
                        .foregroundStyle(Color.inkSecondary)
                }
            }
            .lineLimit(1)
            Spacer(minLength: 8)
            if service.isBroken {
                Text("down")
                    .font(.system(size: 11.5))
                    .foregroundStyle(Color.textProblem)
            }
            if changing.contains(service.id) {
                ProgressView().controlSize(.mini)
            } else {
                ChoiceMark(isOn: watched)
            }
        }
    }

    private func toggle(_ service: WatchedService, on: Bool) {
        changing.insert(service.id)
        Task {
            do {
                try await app.store.watchService(machine.name, service.id, on: on)
                error = nil
            } catch let failure {
                error = CLIError.from(failure)
            }
            changing.remove(service.id)
        }
    }
}

private struct ServicePickerRowStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View { Row(configuration: configuration) }

    private struct Row: View {
        let configuration: Configuration
        @State private var hovering = false

        var body: some View {
            configuration.label
                .padding(.horizontal, 8)
                .padding(.vertical, 6)
                .background(Color.primary.opacity(configuration.isPressed ? 0.14 : hovering ? 0.07 : 0), in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                .contentShape(Rectangle())
                .onHover { hovering = $0 }
        }
    }
}

/// The watched services that are down, as one line of the panel. The panel
/// does not grow with their number.
struct BrokenServices: View {
    let machine: MachineView

    var body: some View {
        let broken = machine.brokenServices
        if let first = broken.first {
            HStack(spacing: 6) {
                Image(systemName: "xmark.circle.fill")
                    .font(.system(size: 11))
                    .foregroundStyle(Color.stateProblem)
                    .accessibilityHidden(true)
                Text(broken.count == 1 ? "\(first.name) is down" : "\(first.name) and \(broken.count - 1) more are down")
                    .font(.system(size: 12, weight: .medium))
                    .foregroundStyle(Color.textProblem)
                    .lineLimit(1)
            }
            .help(broken.map { "\($0.name): \($0.detail ?? "down")" }.joined(separator: "\n"))
            .accessibilityElement(children: .combine)
        }
    }
}
