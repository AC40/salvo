import SwiftUI

// MARK: - Costs

struct CostsView: View {
    @Environment(AppModel.self) private var app

    var body: some View {
        let store = app.store
        DetailPage {
            PageHeader("Costs")
            if let cost = store.cost {
                Card(padding: 0) {
                    VStack(spacing: 0) {
                        summary(cost)
                        if (cost.sessions ?? 0) > 0 {
                            Hairline()
                            DailyCostChart(days: cost.days ?? [], currency: cost.currency)
                                .frame(height: 150)
                                .padding(Space.l)
                        }
                    }
                }
                if (cost.sessions ?? 0) > 0 {
                    machines(cost)
                    if let recent = cost.recent, !recent.isEmpty {
                        PageSection("Sessions") {
                            SessionList(sessions: recent, showsMachine: true, few: 6)
                        }
                    }
                }
                Text(taxLine(store))
                    .font(.small)
                    .foregroundStyle(Color.inkTertiary)
            } else if let error = store.costError {
                Notice(message: error.message, hint: error.hint) {
                    Button("Try Again") { Task { await store.loadCost(force: true) } }
                        .buttonStyle(.salvo(.quiet, .small))
                }
            } else {
                Card {
                    VStack(alignment: .leading, spacing: 12) {
                        Placeholder(width: 120, height: 22)
                        Placeholder(height: 150)
                    }
                }
                .accessibilityLabel("Loading the costs")
            }
        }
        .navigationTitle("Costs")
        .task { await store.loadCost(force: true) }
    }

    private func summary(_ cost: CostSummary) -> some View {
        FactColumns {
            Fact("Last 30 days", caption: "\(cost.sessions ?? 0) \(cost.sessions == 1 ? "session" : "sessions"), \(Format.gb((cost.hours ?? 0).rounded())) h") {
                Text(Format.money(cost.total, cost.currency)).contentTransition(.numericText())
            }
            if let month = cost.month {
                Fact(month.name?.nonEmpty.map { "\($0) so far" } ?? "This month", caption: "\(month.sessions ?? 0) \(month.sessions == 1 ? "session" : "sessions")") {
                    Text(Format.money(month.total, cost.currency)).contentTransition(.numericText())
                }
            }
            if let saved = cost.saved, saved >= 0.01 {
                Fact("Saved in 30 days", caption: "always on: \(Format.money(cost.alwaysOn, cost.currency))") {
                    Text(Format.money(saved, cost.currency))
                        .contentTransition(.numericText())
                }
            }
        }
    }

    private func machines(_ cost: CostSummary) -> some View {
        // A server of the user's own has no cost in Salvo.
        let rows = (cost.machines ?? []).filter { app.store.machine($0.name)?.existing != true }
        let top = max(rows.compactMap(\.total).max() ?? 0, 0.0001)
        return PageSection("Machines") {
            CardList {
                ForEach(rows) { row in
                    Button { app.selection = .machine(row.name) } label: {
                        HStack(spacing: Space.m) {
                            Text(row.name)
                                .font(.strong)
                                .lineLimit(1)
                                .truncationMode(.middle)
                                .frame(width: 110, alignment: .leading)
                            GeometryReader { geometry in
                                Capsule()
                                    .fill(Color.salvoAccent)
                                    .frame(width: max(4, geometry.size.width * (row.total ?? 0) / top), height: 5)
                                    .frame(maxHeight: .infinity, alignment: .center)
                            }
                            .accessibilityHidden(true)
                            Text("\(Format.gb((row.hours ?? 0).rounded())) h")
                                .foregroundStyle(Color.inkSecondary)
                                .frame(width: 50, alignment: .trailing)
                            Text(Format.money(row.total, row.currency ?? cost.currency))
                                .frame(width: 64, alignment: .trailing)
                        }
                        .font(.content)
                        .monospacedDigit()
                        .padding(.horizontal, 14)
                        .frame(height: 40)
                    }
                    .buttonStyle(RowButtonStyle())
                    .disabled(app.store.machine(row.name) == nil)
                }
            }
        }
    }

    private func taxLine(_ store: Store) -> String {
        let tax = store.taxPercent
        return tax > 0 ? "Prices include \(Format.gb(tax)) % tax." : "Prices are without tax. Add yours in Settings."
    }
}

// MARK: - Clouds

struct CloudsView: View {
    @Environment(AppModel.self) private var app
    @State private var removing: String?
    @State private var error: CLIError?

    var body: some View {
        let store = app.store
        DetailPage {
            PageHeader(title: "Clouds", detail: "Your own accounts. Each cloud bills you directly.") {
                Button("Connect a Cloud") { app.sheet = .connectCloud }
                    .buttonStyle(.salvo(store.accounts?.isEmpty == true ? .primary : .quiet))
            }
            if let error { Notice(error) }
            if let accounts = store.accounts {
                if accounts.isEmpty {
                    Card {
                        Text("No cloud is connected yet.")
                            .font(.content)
                            .foregroundStyle(Color.inkSecondary)
                    }
                } else {
                    CardList(inset: Row<EmptyView, EmptyView>.textInset) {
                        ForEach(accounts) { account in
                            AccountRow(account: account, isRemoving: removing == account.name) { remove(account) }
                        }
                    }
                }
            } else if let failure = store.accountsError {
                Notice(failure)
            } else {
                Card { Placeholder(width: 200) }
            }
            if let place = store.catalog?.secretsWhere {
                Label("Your credentials stay on this Mac, in \(place).", systemImage: "lock.fill")
                    .font(.small)
                    .foregroundStyle(Color.inkTertiary)
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .navigationTitle("Clouds")
        .task { await store.loadAccounts() }
    }

    private func remove(_ account: ProviderAccount) {
        removing = account.name
        Task {
            do {
                try await app.store.removeAccount(account.name)
                error = nil
            } catch let failure {
                error = CLIError.from(failure)
            }
            removing = nil
        }
    }
}

private struct AccountRow: View {
    let account: ProviderAccount
    let isRemoving: Bool
    let remove: () -> Void
    @State private var confirming = false

    var body: some View {
        let machines = account.machines ?? []
        Row(title: title, detail: detail(machines)) {
            BrandMark(id: account.kind, size: 20)
        } trailing: {
            HStack(spacing: 8) {
                if confirming {
                    Button("Cancel") { confirming = false }
                        .buttonStyle(.salvo(.quiet, .small))
                    Button(isRemoving ? "Removing…" : "Remove") {
                        confirming = false
                        remove()
                    }
                    .buttonStyle(.salvo(.danger, .small))
                    .disabled(isRemoving)
                } else {
                    Button("Remove…") { confirming = true }
                        .buttonStyle(.salvo(.quiet, .small))
                        .disabled(!machines.isEmpty || isRemoving)
                        .help(machines.isEmpty ? "Remove this account from Salvo. Nothing in the cloud changes." : "Delete its machines first: \(machines.joined(separator: ", "))")
                        .accessibilityLabel("Remove \(account.title ?? account.name)")
                }
            }
        }
        .padding(.vertical, 4)
    }

    private var title: String {
        let title = account.title ?? account.kind ?? account.name
        guard let name = account.accountName?.nonEmpty, name != title else { return title }
        return "\(title) · \(name)"
    }

    private func detail(_ machines: [String]) -> String {
        let count = machines.isEmpty ? "No machines" : machines.joined(separator: ", ")
        return [count, account.location?.nonEmpty.map { "new ones go to \($0)" }].compactMap { $0 }.joined(separator: " · ")
    }
}

// MARK: - Health

struct HealthView: View {
    /// Snapshots show a given result and do not ask again.
    var checksOnAppear = true
    @Environment(AppModel.self) private var app
    @State private var showsPassed = false

    var body: some View {
        let store = app.store
        let findings = store.doctor?.findings ?? []
        // What costs money or does not work comes first.
        let open = findings.filter { $0.level == .fail } + findings.filter { $0.level != .ok && $0.level != .fail }
        let canFix = open.contains { $0.fix?.nonEmpty != nil }
        let passed = findings.filter { $0.level == .ok }
        DetailPage {
            PageHeader(title: "Health", detail: headline(open: open.count, loaded: store.doctor != nil)) {
                HStack(spacing: 8) {
                    Button(store.doctorIsRunning ? "Checking…" : "Check Again") { Task { await store.runDoctor() } }
                        .buttonStyle(.salvo(.quiet))
                    // One run of the CLI fixes all that it can.
                    if canFix {
                        Button(open.count == 1 ? "Fix It" : "Fix All") { Task { await store.runDoctor(fix: true) } }
                            .buttonStyle(.salvo())
                            .help(open.compactMap { $0.fix?.nonEmpty }.joined(separator: "\n"))
                    }
                }
                .disabled(store.doctorIsRunning)
            }
            if let error = store.doctorError { Notice(error) }
            if let fixed = store.doctor?.fixed, !fixed.isEmpty {
                // The CLI's own sentences about what `salvo doctor --fix` did.
                PageSection("Fixed just now") {
                    CardList(inset: Row<EmptyView, EmptyView>.textInset) {
                        ForEach(fixed, id: \.self) { sentence in
                            Row(title: sentence, detail: nil) {
                                Image(systemName: "wrench.and.screwdriver.fill")
                                    .font(.system(size: 12))
                                    .foregroundStyle(Color.stateRunning)
                                    .accessibilityLabel("Fixed")
                            } trailing: {
                                EmptyView()
                            }
                        }
                    }
                }
            }
            if !open.isEmpty {
                CardList(inset: Row<EmptyView, EmptyView>.textInset) {
                    ForEach(Array(open.enumerated()), id: \.offset) { _, finding in
                        FindingRow(finding: finding)
                    }
                }
            }
            if !passed.isEmpty {
                CardList(inset: Row<EmptyView, EmptyView>.textInset) {
                    Button { withAnimation(.salvo) { showsPassed.toggle() } } label: {
                        Row(title: passed.count == 1 ? "1 check passed" : "\(passed.count) checks passed", detail: nil) {
                            Image(systemName: "checkmark.circle.fill")
                                .font(.system(size: 14))
                                .foregroundStyle(Color.stateRunning)
                                .accessibilityHidden(true)
                        } trailing: {
                            Label(showsPassed ? "Hide" : "Show", systemImage: "chevron.down")
                                .labelStyle(DisclosureLabel(open: showsPassed))
                                .font(.small)
                                .foregroundStyle(Color.inkSecondary)
                        }
                    }
                    .buttonStyle(RowButtonStyle())
                    if showsPassed {
                        ForEach(Array(passed.enumerated()), id: \.offset) { _, finding in
                            FindingRow(finding: finding)
                        }
                    }
                }
            } else if store.doctor == nil, store.doctorError == nil {
                CardList {
                    ForEach(0..<3, id: \.self) { _ in
                        Placeholder(width: 220).padding(.horizontal, 14).frame(height: 44)
                    }
                }
                .accessibilityLabel("Checking the setup")
            }
        }
        .navigationTitle("Health")
        .task { if checksOnAppear { await store.runDoctor() } }
    }

    private func headline(open: Int, loaded: Bool) -> String {
        if !loaded { return "Looking at the setup, your clouds, and forgotten costs…" }
        if open == 0 { return "Everything is in order." }
        return open == 1 ? "One thing needs a look." : "\(open) things need a look."
    }
}

private struct FindingRow: View {
    let finding: Finding

    var body: some View {
        Row(title: finding.title ?? "", detail: detail) {
            icon.font(.system(size: 14))
        } trailing: {
            EmptyView()
        }
        .accessibilityElement(children: .combine)
    }

    private var detail: String? {
        // A command to run is what the button does. Other advice is for the user.
        let advice = finding.level == .ok ? nil : finding.fix?.nonEmpty.flatMap { $0.hasPrefix("Run: salvo") ? nil : $0 }
        return [finding.detail?.nonEmpty, advice].compactMap { $0 }.joined(separator: " ").nonEmpty
    }

    @ViewBuilder
    private var icon: some View {
        switch finding.level {
        case .ok:
            Image(systemName: "checkmark").foregroundStyle(Color.inkTertiary).accessibilityLabel("In order")
        case .warn:
            Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(Color.stateChanging).accessibilityLabel("Warning")
        case .fail:
            Image(systemName: "xmark.octagon.fill").foregroundStyle(Color.stateProblem).accessibilityLabel("Problem")
        default:
            Image(systemName: "questionmark.circle.fill").foregroundStyle(Color.inkSecondary).accessibilityLabel(finding.level.rawValue)
        }
    }
}
