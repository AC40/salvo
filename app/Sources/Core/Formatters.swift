import Foundation

/// Text for numbers and times, in the same form as the CLI prints them.
enum Format {
    /// The name of an agent's project, not its whole path. A worktree is
    /// named by its repository: "~/.t3/worktrees/example.com/t3-823f"
    /// and "~/dev/salvo/.claude/worktrees/fix" give "example.com" and "salvo".
    static func projectName(_ path: String?) -> String {
        let parts = (path ?? "").split(separator: "/").map(String.init)
        if let index = parts.lastIndex(of: "worktrees") {
            // An agent's own worktrees sit inside the repository.
            if index >= 2, [".claude", ".codex"].contains(parts[index - 1]) { return parts[index - 2] }
            if index + 1 < parts.count { return parts[index + 1] }
        }
        return parts.last ?? ""
    }

    static func symbol(_ currency: String?) -> String {
        switch currency?.uppercased() {
        case "EUR", nil, "": return "€"
        case "USD": return "$"
        case "GBP": return "£"
        case "CHF": return "CHF"
        default: return currency ?? "€"
        }
    }

    private static func number(_ value: Double, digits: Int) -> String {
        value.formatted(.number.precision(.fractionLength(digits)).locale(Locale(identifier: "en_US_POSIX")).grouping(.never))
    }

    /// "€ 5.82"
    static func money(_ value: Double?, _ currency: String?) -> String {
        "\(symbol(currency)) \(number(value ?? 0, digits: 2))"
    }

    /// "€ 0.030/h". Hourly prices need three digits to tell sizes apart.
    static func hourly(_ value: Double?, _ currency: String?) -> String {
        "\(symbol(currency)) \(number(value ?? 0, digits: 3))/h"
    }

    /// "€ 5" for a rough monthly figure, "€ 0.80" below 2.
    static func rough(_ value: Double?, _ currency: String?) -> String {
        let value = value ?? 0
        if value < 2 { return money(value, currency) }
        return "\(symbol(currency)) \(number(value.rounded(), digits: 0))"
    }

    /// "8 CPUs, 16 GB"
    static func shape(cpus: Int?, memGb: Double?) -> String {
        var parts: [String] = []
        if let cpus { parts.append(cpus == 1 ? "1 CPU" : "\(cpus) CPUs") }
        if let memGb { parts.append("\(gb(memGb)) GB") }
        return parts.joined(separator: ", ")
    }

    static func gb(_ value: Double) -> String {
        value == value.rounded() ? number(value, digits: 0) : number(value, digits: 1)
    }

    /// "2 h 2 min", "14 min", "40 s"
    static func duration(_ seconds: TimeInterval) -> String {
        let total = Int(max(0, seconds).rounded())
        if total < 60 { return "\(total) s" }
        let minutes = total / 60
        if minutes < 60 { return "\(minutes) min" }
        let hours = minutes / 60
        let rest = minutes % 60
        return rest == 0 ? "\(hours) h" : "\(hours) h \(rest) min"
    }

    /// How long something has been up: days from the second one on, "12 days".
    static func uptime(_ seconds: TimeInterval) -> String {
        let days = Int(max(0, seconds)) / 86400
        return days >= 2 ? "\(days) days" : duration(seconds)
    }

    /// A running clock: "0:42", "12:05", "1:05:10"
    static func stopwatch(_ seconds: TimeInterval) -> String {
        let total = Int(max(0, seconds))
        let hours = total / 3600
        let minutes = (total % 3600) / 60
        let rest = total % 60
        if hours > 0 { return String(format: "%d:%02d:%02d", hours, minutes, rest) }
        return String(format: "%d:%02d", minutes, rest)
    }

    /// "in 12 min", "in 2 h 5 min", "now"
    static func until(_ date: Date, from now: Date) -> String {
        let seconds = date.timeIntervalSince(now)
        if seconds < 45 { return "now" }
        return "in \(duration(max(60, seconds)))"
    }

    /// "6 min ago", "just now"
    static func ago(_ date: Date, from now: Date) -> String {
        let seconds = now.timeIntervalSince(date)
        if seconds < 60 { return "just now" }
        return "\(duration(seconds)) ago"
    }

    /// "01:53". The same form as in the CLI's sentences, which stand next
    /// to it in the app.
    static func clock(_ date: Date) -> String {
        date.formatted(.dateTime.hour(.twoDigits(amPM: .omitted)).minute(.twoDigits).locale(Locale(identifier: "en_GB")))
    }

    /// "Tue 15 Dec, 09:11"
    static func sessionStart(_ date: Date) -> String {
        date.formatted(.dateTime.weekday(.abbreviated).day().month(.abbreviated).hour().minute())
    }

    static func percent(_ value: Double?) -> String {
        "\(Int((value ?? 0).rounded())) %"
    }

    /// "idle 30 min" from a session record becomes "Stopped itself after 30 idle minutes".
    static func stopReason(_ reason: String?) -> String {
        guard let reason = reason?.nonEmpty else { return "Stopped" }
        if let minutes = idleMinutes(in: reason) {
            return "Stopped itself after \(minutes) idle minutes"
        }
        if reason == "salvo down" { return "You stopped it" }
        return reason.prefix(1).uppercased() + reason.dropFirst()
    }

    static func idleMinutes(in reason: String?) -> Int? {
        guard let reason, reason.hasPrefix("idle") else { return nil }
        return reason.split(separator: " ").compactMap { Int($0) }.first
    }
}

extension MachineView {
    /// "demo-8 · 8 CPUs, 16 GB"
    var shapeLine: String {
        [type, Format.shape(cpus: cpus, memGb: memGb).nonEmpty].compactMap { $0 }.joined(separator: " · ")
    }

    /// The idle rule in words.
    var idleRule: String {
        if existing { return "Salvo never stops it." }
        if config?.alwaysOn == true || status?.idle?.policy?.never == true {
            return "Stays up until you stop it."
        }
        let minutes = status?.idle?.policy?.minutes ?? config?.idleMinutes ?? 30
        return "Stops itself after \(minutes) idle minutes."
    }

    /// Where a server of the user's own runs: "Google Cloud · n4d-standard-8".
    var serverPlace: String {
        let title = providerTitle?.nonEmpty ?? "Your server"
        let type = config?.existing?.type?.nonEmpty ?? type?.nonEmpty
        return [title, type].compactMap { $0 }.joined(separator: " · ")
    }

    /// A server of the user's own can start when it has a start command.
    var canStart: Bool { config?.existing?.up?.nonEmpty != nil }

    /// When a server of the user's own booted. The result of `salvo add`
    /// can leave `server.created` unset; the agent's `booted` knows it.
    var bootedAt: Date? {
        server?.created.ifSet ?? status?.booted.ifSet
    }

    /// How Salvo reaches a server of the user's own: "dev@203.0.113.7".
    var sshTarget: String? {
        guard let address = config?.existing?.address?.nonEmpty ?? server?.publicIp?.nonEmpty else { return nil }
        guard let user = config?.user?.nonEmpty else { return address }
        return "\(user)@\(address)"
    }

    /// Watched services that are down.
    var brokenServices: [WatchedService] { (services ?? []).filter(\.isBroken) }

    /// Salvo has no agent on it, so it knows nothing about coding agents and tools.
    var isWatchOnly: Bool { config?.existing?.watchOnly == true }

    /// The tools still install, behind the user's work.
    var isInstallingTools: Bool { status?.setup?.isRunning == true }

    /// "Installing your tools: Docker", while they install.
    var installLine: String? {
        guard isInstallingTools else { return nil }
        return ["Installing your tools", status?.setup?.title?.nonEmpty].compactMap { $0 }.joined(separator: ": ")
    }

    /// The logins that wait for the user. None while the tools install: a
    /// login needs its tool.
    var openLogins: [ToolState] {
        isInstallingTools ? [] : (status?.tools ?? []).filter(\.needsLogin)
    }

    var activeAgents: [AgentSession] {
        (status?.agents ?? []).filter { $0.active == true }
    }
}
