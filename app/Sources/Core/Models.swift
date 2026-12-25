import Foundation

// The shapes of docs/CLI-JSON.md. Every field that the CLI may leave out is
// optional, unknown fields are ignored, and enum-like strings keep values that
// this version does not know yet.

// MARK: - Open enums

/// A string from the CLI with a set of known values. A value that this version
/// of the app does not know still decodes, and compares as itself.
protocol OpenEnum: RawRepresentable, Hashable, Decodable, Sendable where RawValue == String {
    init(rawValue: String)
}

extension OpenEnum {
    init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        self.init(rawValue: (try? container.decode(String.self)) ?? "")
    }
}

struct MachineState: OpenEnum {
    let rawValue: String
    init(rawValue: String) { self.rawValue = rawValue }

    static let off = MachineState(rawValue: "off")
    static let starting = MachineState(rawValue: "starting")
    static let running = MachineState(rawValue: "running")
    static let stopping = MachineState(rawValue: "stopping")
    static let unreachable = MachineState(rawValue: "unreachable")
    static let error = MachineState(rawValue: "error")

    var isKnown: Bool {
        [.off, .starting, .running, .stopping, .unreachable, .error].contains(self)
    }
    /// The server exists, so the machine costs money.
    var hasServer: Bool { self == .running || self == .unreachable || self == .stopping }
    var isChanging: Bool { self == .starting || self == .stopping }
    var needsAttention: Bool { self == .unreachable || self == .error }
}

struct EventKind: OpenEnum {
    let rawValue: String
    init(rawValue: String) { self.rawValue = rawValue }

    static let stepStart = EventKind(rawValue: "step_start")
    static let stepDone = EventKind(rawValue: "step_done")
    static let stepSkip = EventKind(rawValue: "step_skip")
    static let stepFail = EventKind(rawValue: "step_fail")
    static let log = EventKind(rawValue: "log")
    static let note = EventKind(rawValue: "note")
    static let warn = EventKind(rawValue: "warn")
    /// The user can log in and work. The command goes on with things that
    /// nobody waits for. An older CLI does not send it.
    static let ready = EventKind(rawValue: "ready")
}

struct LoginKind: OpenEnum {
    let rawValue: String
    init(rawValue: String) { self.rawValue = rawValue }

    static let start = LoginKind(rawValue: "start")
    static let output = LoginKind(rawValue: "output")
    static let link = LoginKind(rawValue: "link")
    /// A yes/no question. The answer goes back as the line "yes" or "no".
    static let ask = LoginKind(rawValue: "ask")
    static let done = LoginKind(rawValue: "done")
    static let failed = LoginKind(rawValue: "failed")
    static let skipped = LoginKind(rawValue: "skipped")
    /// The login goes on in a terminal window that the app opened.
    static let moved = LoginKind(rawValue: "moved")
}

struct FindingLevel: OpenEnum {
    let rawValue: String
    init(rawValue: String) { self.rawValue = rawValue }

    static let ok = FindingLevel(rawValue: "ok")
    static let warn = FindingLevel(rawValue: "warn")
    static let fail = FindingLevel(rawValue: "fail")
}

// MARK: - MachineView

struct MachineView: Decodable, Equatable, Identifiable, Sendable {
    var name: String
    var config: MachineConfig?
    var providerKind: String?
    var providerTitle: String?
    var isDefault: Bool
    var state: MachineState
    var summary: String
    var hint: String?
    var error: String?
    var op: MachineOp?
    var server: ServerInfo?
    var status: AgentStatus?
    var statusAge: Double?
    var type: String?
    var cpus: Int?
    var memGb: Double?
    var hourly: Double?
    var currency: String?
    var billingUnit: String?
    var tailscaleName: String?
    var ssh: String?
    var lastSession: SessionRecord?
    var monthCost: Double?
    /// A server that the user had already and added with `salvo add`. Salvo
    /// watches it, sets up its tools and runs its logins, but never starts,
    /// stops, resizes or deletes it. It has no price.
    var existing: Bool
    /// The services that Salvo watches on the machine.
    var services: [WatchedService]?
    /// A server that the user wants alerts for is down.
    var alarm: Bool?
    /// The start ended before the machine was ready. It goes on with another start.
    var cutOff: Bool?

    var id: String { name }

    enum CodingKeys: String, CodingKey {
        case name, config, providerKind, providerTitle, isDefault, state, summary, hint, error, op
        case server, status, statusAge, type, cpus, memGb, hourly, currency, billingUnit
        case tailscaleName, ssh, lastSession, monthCost, existing, services, alarm, cutOff
    }

    init(name: String, state: MachineState = .off, summary: String = "") {
        self.name = name
        self.state = state
        self.summary = summary
        self.isDefault = false
        self.existing = false
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        name = try c.decode(String.self, forKey: .name)
        config = try? c.decodeIfPresent(MachineConfig.self, forKey: .config)
        providerKind = try? c.decodeIfPresent(String.self, forKey: .providerKind)
        providerTitle = try? c.decodeIfPresent(String.self, forKey: .providerTitle)
        isDefault = (try? c.decodeIfPresent(Bool.self, forKey: .isDefault)) ?? false
        state = (try? c.decodeIfPresent(MachineState.self, forKey: .state)) ?? MachineState(rawValue: "")
        summary = (try? c.decodeIfPresent(String.self, forKey: .summary)) ?? ""
        hint = (try? c.decodeIfPresent(String.self, forKey: .hint)).flatMap(\.nonEmpty)
        error = (try? c.decodeIfPresent(String.self, forKey: .error)).flatMap(\.nonEmpty)
        op = try? c.decodeIfPresent(MachineOp.self, forKey: .op)
        server = try? c.decodeIfPresent(ServerInfo.self, forKey: .server)
        status = try? c.decodeIfPresent(AgentStatus.self, forKey: .status)
        statusAge = try? c.decodeIfPresent(Double.self, forKey: .statusAge)
        type = try? c.decodeIfPresent(String.self, forKey: .type)
        cpus = try? c.decodeIfPresent(Int.self, forKey: .cpus)
        memGb = try? c.decodeIfPresent(Double.self, forKey: .memGb)
        hourly = try? c.decodeIfPresent(Double.self, forKey: .hourly)
        currency = try? c.decodeIfPresent(String.self, forKey: .currency)
        billingUnit = try? c.decodeIfPresent(String.self, forKey: .billingUnit)
        tailscaleName = (try? c.decodeIfPresent(String.self, forKey: .tailscaleName)).flatMap(\.nonEmpty)
        ssh = try? c.decodeIfPresent(String.self, forKey: .ssh)
        lastSession = try? c.decodeIfPresent(SessionRecord.self, forKey: .lastSession)
        monthCost = try? c.decodeIfPresent(Double.self, forKey: .monthCost)
        services = try? c.decodeIfPresent([WatchedService].self, forKey: .services)
        alarm = try? c.decodeIfPresent(Bool.self, forKey: .alarm)
        cutOff = try? c.decodeIfPresent(Bool.self, forKey: .cutOff)
        existing = (try? c.decodeIfPresent(Bool.self, forKey: .existing)) ?? false
            || providerKind == "existing" || config?.existing != nil
    }
}

struct MachineConfig: Decodable, Equatable, Sendable {
    var provider: String?
    var location: String?
    var size: String?
    var arch: String?
    var volumeGb: Int?
    var user: String?
    var idleMinutes: Int?
    var alwaysOn: Bool?
    var maxHours: Double?
    var spot: Bool?
    var tools: [String]?
    var note: String?
    /// The ids of the watched services: `tailscaled`, `user:rex`, `docker:redis`.
    var services: [String]?
    /// Salvo tells the user when the machine or a watched service goes down.
    var alerts: Bool?
    /// Set for a server that the user added with `salvo add`.
    var existing: ExistingServer?
}

extension MachineConfig {
    enum CodingKeys: String, CodingKey {
        case provider, location, size, arch, volumeGb, user, idleMinutes, alwaysOn, maxHours, spot, tools, note, services, alerts, existing
    }

    // Field by field, so that one odd value does not lose the whole config.
    // In an extension, so that the memberwise initializer stays.
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        provider = try? c.decodeIfPresent(String.self, forKey: .provider)
        location = try? c.decodeIfPresent(String.self, forKey: .location)
        size = try? c.decodeIfPresent(String.self, forKey: .size)
        arch = try? c.decodeIfPresent(String.self, forKey: .arch)
        volumeGb = try? c.decodeIfPresent(Int.self, forKey: .volumeGb)
        user = try? c.decodeIfPresent(String.self, forKey: .user)
        idleMinutes = try? c.decodeIfPresent(Int.self, forKey: .idleMinutes)
        alwaysOn = try? c.decodeIfPresent(Bool.self, forKey: .alwaysOn)
        maxHours = try? c.decodeIfPresent(Double.self, forKey: .maxHours)
        spot = try? c.decodeIfPresent(Bool.self, forKey: .spot)
        tools = try? c.decodeIfPresent([String].self, forKey: .tools)
        note = try? c.decodeIfPresent(String.self, forKey: .note)
        services = try? c.decodeIfPresent([String].self, forKey: .services)
        alerts = try? c.decodeIfPresent(Bool.self, forKey: .alerts)
        existing = try? c.decodeIfPresent(ExistingServer.self, forKey: .existing)
    }
}

/// What Salvo knows about a server that it did not make: `config.existing`.
struct ExistingServer: Decodable, Equatable, Sendable {
    /// What the user gave to `salvo add`: a host of the SSH config, or user@address.
    var sshHost: String?
    var address: String?
    var port: Int?
    var home: String?
    /// `gcp`, `azure`, `hetzner`, or absent for a server outside a known cloud.
    var cloud: String?
    var type: String?
    var zone: String?
    var arch: String?
    /// The tools that were on the server before Salvo came. Salvo leaves their setup alone.
    var found: [String]?
    /// The command on this Mac that starts the server when it is off.
    var up: String?
    /// The command on this Mac that stops it. Absent: `systemctl poweroff` on the server.
    var down: String?
    /// The hardware address of its network card, for Wake-on-LAN.
    var mac: String?
    /// Salvo installed nothing on it: no agent and no tools.
    var watchOnly: Bool?
}

struct ServiceState: OpenEnum {
    let rawValue: String
    init(rawValue: String) { self.rawValue = rawValue }

    static let up = ServiceState(rawValue: "up")
    static let down = ServiceState(rawValue: "down")
    static let starting = ServiceState(rawValue: "starting")
    static let missing = ServiceState(rawValue: "missing")
    static let unknown = ServiceState(rawValue: "unknown")
}

/// A service on a server: one that Salvo watches, or one that it could watch.
struct WatchedService: Decodable, Equatable, Sendable, Identifiable {
    var id: String
    var title: String?
    var about: String?
    var state: ServiceState
    var detail: String?
    var since: Date?
    /// Somebody set it up on this server. Only in `salvo services ls`.
    var own: Bool?
    var watched: Bool?

    var name: String { title?.nonEmpty ?? id }
    var isBroken: Bool { state == .down || state == .missing }
    /// The product whose mark stands next to the service.
    var brand: String {
        if id.hasPrefix("docker:") { return "docker" }
        let unit = id.hasPrefix("user:") ? String(id.dropFirst(5)) : id
        return unit == "tailscaled" ? "tailscale" : unit
    }
}

/// One alert of `salvo watch`: a server or a service went down, or is back.
struct AlertInfo: Decodable, Equatable, Sendable, Identifiable {
    var id: Int64
    var time: Date?
    var kind: String?
    var machine: String?
    var service: String?
    var title: String
    var text: String?
}

struct MachineOp: Decodable, Equatable, Sendable {
    var kind: String?
    var step: String?
    var title: String?
    var pid: Int?
    var started: Date?
}

struct ServerInfo: Decodable, Equatable, Sendable {
    var id: String?
    var name: String?
    var location: String?
    var type: String?
    var arch: String?
    var status: String?
    var publicIp: String?
    var created: Date?
    var spot: Bool?
}

struct AgentStatus: Decodable, Equatable, Sendable {
    var agentVersion: String?
    var now: Date?
    var booted: Date?
    var created: Date?
    var armed: Bool?
    var idle: IdleInfo?
    var billing: BillingInfo?
    var system: SystemInfo?
    var agents: [AgentSession]?
    var history: [HistorySample]?
    var network: NetworkInfo?
    var tools: [ToolState]?
    var problems: [String]?
    /// The install of the tools that runs, or ran, on the server by itself.
    var setup: SetupInfo?
}

/// An install on the server that goes on behind the user's work.
struct SetupInfo: Decodable, Equatable, Sendable {
    /// "running", "done" or "failed".
    var phase: String?
    /// The part that runs now, such as "Docker".
    var title: String?
    /// The tools that did not install. "system" stands for the system packages.
    var failed: [String]?
    /// The last line of output of a part that failed.
    var error: String?

    var isRunning: Bool { phase == "running" }
    var hasFailed: Bool { phase == "failed" }
}

struct IdleInfo: Decodable, Equatable, Sendable {
    var active: Bool?
    var reasons: [IdleReason]?
    var lastActive: Date?
    var idleSeconds: Double?
    var stopAt: Date?
    var keepUntil: Date?
    var summary: String?
    var policy: IdlePolicy?
}

struct IdleReason: Decodable, Equatable, Sendable {
    var kind: String?
    var detail: String?
}

struct IdlePolicy: Decodable, Equatable, Sendable {
    var minutes: Int?
    var never: Bool?
    var maxHours: Double?
}

struct BillingInfo: Decodable, Equatable, Sendable {
    var hourly: Double?
    var currency: String?
    var unit: String?
    var cost: Double?
    var paidUntil: Date?
}

struct SystemInfo: Decodable, Equatable, Sendable {
    var cpus: Int?
    var load1: Double?
    var cpuPercent: Double?
    var memTotalMb: Double?
    var memUsedMb: Double?
    var homeTotalGb: Double?
    var homeUsedGb: Double?
    var rootTotalGb: Double?
    var rootUsedGb: Double?
    var containers: Int?
    var sshSessions: Int?
}

struct AgentSession: Decodable, Equatable, Sendable, Hashable {
    var tool: String?
    var project: String?
    var lastActive: Date?
    var active: Bool?
}

struct HistorySample: Decodable, Equatable, Sendable {
    var t: Double
    var cpu: Double?
    var mem: Double?
    var active: Bool?

    var date: Date { Date(timeIntervalSince1970: t) }
}

struct NetworkInfo: Decodable, Equatable, Sendable {
    var tailscaleName: String?
    var tailscaleIp: String?
    var tailscaleState: String?
}

struct ToolState: Decodable, Equatable, Identifiable, Sendable {
    var id: String
    var installed: Bool?
    /// Absent for a tool without a login.
    var loggedIn: Bool?
    var version: String?
    var detail: String?

    var needsLogin: Bool { installed != false && loggedIn == false }
}

struct SessionRecord: Decodable, Equatable, Sendable, Identifiable {
    var machine: String?
    var provider: String?
    var type: String?
    var start: Date?
    var end: Date?
    var billedSeconds: Double?
    var hourly: Double?
    var cost: Double?
    var currency: String?
    var reason: String?
    var costWithTax: Double?

    var id: String { "\(machine ?? "")-\(start?.timeIntervalSince1970 ?? 0)" }

    /// The cost with the user's tax. The CLI sends `cost_with_tax` in some
    /// places only; elsewhere the app adds the tax.
    func cost(taxPercent: Double) -> Double {
        if let costWithTax { return costWithTax }
        return (cost ?? 0) * (1 + taxPercent / 100)
    }

    var duration: TimeInterval? {
        guard let start, let end else { return nil }
        return end.timeIntervalSince(start)
    }
}

// MARK: - Lines

struct StepEvent: Decodable, Equatable, Sendable {
    var time: Date?
    var machine: String?
    var kind: EventKind
    var step: String?
    var title: String?
    var detail: String?
    var hint: String?
    var seconds: Double?
}

struct LoginEvent: Decodable, Equatable, Sendable {
    var tool: String?
    var kind: LoginKind
    var title: String?
    var help: String?
    var text: String?
    var url: String?
    var detail: String?
    /// The name of an `ask` line, such as "github-copy".
    var id: String?
    /// The things to choose from in an `ask` line.
    var options: [LoginOption]?
    /// True when the user may choose more than one option.
    var multiple: Bool?
}

/// One choice of an `ask` line: a GitHub login of this Mac.
struct LoginOption: Decodable, Equatable, Sendable, Identifiable {
    var id: String
    var label: String
    var detail: String?
    var selected: Bool?
    /// Shown, but not to choose: the detail says why.
    var disabled: Bool?
}

struct WatchFrame: Decodable, Equatable, Sendable {
    var machines: [MachineView]
    /// The last alerts, oldest first.
    var alerts: [AlertInfo]?
    var time: Date?
    /// The clouds have answered and the servers not yet: the states are of
    /// now, and what the servers do is from the last look.
    var early: Bool?
}

struct ErrorLine: Decodable, Sendable {
    struct Body: Decodable, Sendable {
        var message: String?
        var hint: String?
        var code: String?
    }
    var error: Body
}

// MARK: - Results

/// `salvo services`: the watched services of a machine.
struct ServicesResult: Decodable, Sendable {
    var machine: String?
    var alerts: Bool?
    var services: [WatchedService]?
}

/// `salvo services ls`: the services that a server has.
struct AvailableServices: Decodable, Sendable {
    var available: [WatchedService]?
}

struct MachineList: Decodable, Sendable {
    var machines: [MachineView]?
}

struct UpResult: Decodable, Sendable {
    var machine: MachineView?
    var alreadyUp: Bool?
    var seconds: Double?
    var newVolume: Bool?
    var needLogin: [String]?
    /// The tools install on the server by themselves now.
    var toolsInstalling: Bool?
}

struct DownResult: Decodable, Sendable {
    var machine: String?
    var wasOff: Bool?
    var session: SessionRecord?
    var seconds: Double?
}

struct KeepResult: Decodable, Sendable {
    var machine: String?
    var keep: String?
}

struct MachineChange: Decodable, Sendable {
    var name: String?
    var config: MachineConfig?
    var notes: [String]?
}

struct RemoveResult: Decodable, Sendable {
    var removed: String?
    /// True when the machine was a server of the user's own: Salvo took its
    /// agent and key off, and the server and its files stay.
    var existing: Bool?

    enum CodingKeys: String, CodingKey { case removed, existing }
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        existing = try? c.decodeIfPresent(Bool.self, forKey: .existing)
        if let text = try? c.decode(String.self, forKey: .removed) {
            removed = text
        } else if let flag = try? c.decode(Bool.self, forKey: .removed) {
            removed = flag ? "" : nil
        }
    }
}

/// `salvo add --list`: the hosts of the user's SSH config.
struct AddHostList: Decodable, Sendable, Equatable {
    var hosts: [AddHost]?
}

struct AddHost: Decodable, Sendable, Equatable, Identifiable, Hashable {
    /// The name in the SSH config, which `salvo add` takes.
    var host: String
    var address: String?
    var user: String?
    /// The machine name that `salvo add` would give it.
    var name: String?
    /// Set when the host is added already, under this machine name.
    var machine: String?

    var id: String { host }

    /// "dev@203.0.113.7"
    var target: String {
        let address = address?.nonEmpty ?? host
        guard let user = user?.nonEmpty else { return address }
        return "\(user)@\(address)"
    }

    var isAdded: Bool { machine?.isEmpty == false }

    enum CodingKeys: String, CodingKey { case host, address, user, name, machine }
    init(host: String, address: String? = nil, user: String? = nil, name: String? = nil, machine: String? = nil) {
        self.host = host
        self.address = address
        self.user = user
        self.name = name
        self.machine = machine
    }
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        host = (try? c.decode(String.self, forKey: .host)) ?? ""
        address = try? c.decodeIfPresent(String.self, forKey: .address)
        user = try? c.decodeIfPresent(String.self, forKey: .user)
        name = try? c.decodeIfPresent(String.self, forKey: .name)
        machine = (try? c.decodeIfPresent(String.self, forKey: .machine)).flatMap(\.nonEmpty)
    }
}

struct DefaultResult: Decodable, Sendable {
    var `default`: String?
}

struct Catalog: Decodable, Sendable, Equatable {
    var providers: [ProviderKindInfo]?
    var detected: [DetectedLogin]?
    var sizes: [SizeSpec]?
    var tools: [ToolSpec]?
    var toolGroups: [ToolGroup]?
    var defaultTools: [String]?
    var defaultUser: String?
    var settable: [SettableKey]?
    var sshIncluded: Bool?
    var skillInstalled: Bool?
    var secretsWhere: String?
    var version: String?
    var configPath: String?

    func tool(_ id: String?) -> ToolSpec? {
        guard let id else { return nil }
        return tools?.first { $0.id == id }
    }
    func toolTitle(_ id: String?) -> String {
        tool(id)?.title ?? id ?? "A tool"
    }
    func provider(kind: String?) -> ProviderKindInfo? {
        providers?.first { $0.kind == kind }
    }
}

struct ProviderKindInfo: Decodable, Sendable, Equatable, Identifiable {
    struct Billing: Decodable, Sendable, Equatable {
        var unit: String?
        var minSeconds: Double?
        var stoppedIsBilled: Bool?
    }
    var kind: String
    var title: String?
    var tagline: String?
    var fields: [ProviderField]?
    var setupUrl: String?
    var setupSteps: [String]?
    var billing: Billing?
    var defaultLocation: String?
    var currency: String?

    var id: String { kind }
    var displayTitle: String { title ?? kind }
}

struct ProviderField: Decodable, Sendable, Equatable, Identifiable {
    var key: String
    var label: String?
    var help: String?
    var secret: Bool?
    var optional: Bool?
    var multiline: Bool?

    var id: String { key }
}

struct DetectedLogin: Decodable, Sendable, Equatable {
    var kind: String?
    var source: String?
}

struct SizeSpec: Decodable, Sendable, Equatable {
    var name: String
    var cpus: Int?
    var memGb: Double?
    var `for`: String?
}

struct ToolSpec: Decodable, Sendable, Equatable, Identifiable {
    var id: String
    var title: String?
    var summary: String?
    var group: String?
    var `default`: Bool?
    var builtIn: Bool?
    var needs: [String]?
    var loginTitle: String?
    var loginHelp: String?
    var hasLogin: Bool?
}

/// `tool_groups` and `settable` use capital keys in the CLI today (`ID`,
/// `Title`, `Key`, `Help`). The app accepts both spellings.
struct ToolGroup: Decodable, Sendable, Equatable, Identifiable {
    var id: String
    var title: String

    private struct AnyKey: CodingKey {
        var stringValue: String
        var intValue: Int? { nil }
        init(_ string: String) { stringValue = string }
        init?(stringValue: String) { self.stringValue = stringValue }
        init?(intValue: Int) { nil }
    }
    init(id: String, title: String) { self.id = id; self.title = title }
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: AnyKey.self)
        id = (try? c.decode(String.self, forKey: AnyKey("id"))) ?? (try? c.decode(String.self, forKey: AnyKey("ID"))) ?? ""
        title = (try? c.decode(String.self, forKey: AnyKey("title"))) ?? (try? c.decode(String.self, forKey: AnyKey("Title"))) ?? id
    }
}

struct SettableKey: Decodable, Sendable, Equatable, Identifiable {
    var key: String
    var help: String

    var id: String { key }

    private struct AnyKey: CodingKey {
        var stringValue: String
        var intValue: Int? { nil }
        init(_ string: String) { stringValue = string }
        init?(stringValue: String) { self.stringValue = stringValue }
        init?(intValue: Int) { nil }
    }
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: AnyKey.self)
        key = (try? c.decode(String.self, forKey: AnyKey("key"))) ?? (try? c.decode(String.self, forKey: AnyKey("Key"))) ?? ""
        help = (try? c.decode(String.self, forKey: AnyKey("help"))) ?? (try? c.decode(String.self, forKey: AnyKey("Help"))) ?? ""
    }
}

struct SizesResult: Decodable, Sendable, Equatable {
    var account: String?
    var location: String?
    var arch: String?
    var sizes: [SizeOffer]?
    var offers: [Offer]?
}

struct SizeOffer: Decodable, Sendable, Equatable, Identifiable {
    var name: String
    var cpus: Int?
    var memGb: Double?
    var `for`: String?
    var pick: Offer?
    var hourlyWithTax: Double?
    var monthAt8h: Double?
    var monthAlwaysOn: Double?

    var id: String { name }

    // `month_at_8h` becomes "monthAt8H" in Foundation's snake case rule.
    enum CodingKeys: String, CodingKey {
        case name, cpus, memGb, `for`, pick, hourlyWithTax, monthAlwaysOn
        case monthAt8h = "monthAt8H"
    }
}

struct Offer: Decodable, Sendable, Equatable {
    var type: String?
    var arch: String?
    var cpus: Int?
    var memGb: Double?
    var diskGb: Double?
    var hourly: Double?
    var currency: String?
    var available: Bool?
    var family: String?
}

struct CostSummary: Decodable, Sendable, Equatable {
    var from: Date?
    var to: Date?
    var currency: String?
    var total: Double?
    var alwaysOn: Double?
    var saved: Double?
    var hours: Double?
    var sessions: Int?
    var machines: [MachineCost]?
    var days: [DayCost]?
    var recent: [SessionRecord]?
    /// The current calendar month, with tax.
    var month: MonthCost?
}

struct MonthCost: Decodable, Sendable, Equatable {
    var name: String?
    var total: Double?
    var alwaysOn: Double?
    var saved: Double?
    var hours: Double?
    var sessions: Int?
}

struct MachineCost: Decodable, Sendable, Equatable, Identifiable {
    var name: String
    var total: Double?
    var hours: Double?
    var sessions: Int?
    var currency: String?

    var id: String { name }
}

struct DayCost: Decodable, Sendable, Equatable, Identifiable {
    var day: String
    var total: Double?
    var hours: Double?

    var id: String { day }
    var date: Date? {
        var parts = day.split(separator: "-").compactMap { Int($0) }
        guard parts.count == 3 else { return nil }
        parts.reverse()
        return Calendar.current.date(from: DateComponents(year: parts[2], month: parts[1], day: parts[0], hour: 12))
    }
}

struct ProviderList: Decodable, Sendable {
    var providers: [ProviderAccount]?
}

struct ProviderAccount: Decodable, Sendable, Equatable, Identifiable {
    var name: String
    var kind: String?
    var title: String?
    var location: String?
    var accountId: String?
    var accountName: String?
    var machines: [String]?

    var id: String { name }
}

struct ProviderAddResult: Decodable, Sendable {
    struct Account: Decodable, Sendable {
        var id: String?
        var name: String?
    }
    var name: String?
    var kind: String?
    var location: String?
    var account: Account?
}

struct LocationsResult: Decodable, Sendable {
    var locations: [CloudLocation]?
}

struct CloudLocation: Decodable, Sendable, Equatable, Identifiable, Hashable {
    var id: String
    var city: String?
    var country: String?
    var group: String?

    var label: String {
        let place = [city, country].compactMap { $0?.nonEmpty }.joined(separator: ", ")
        return place.isEmpty ? id : "\(place) (\(id))"
    }
}

struct ToolsResult: Decodable, Sendable {
    var machine: String?
    var tools: [ToolState]?
}

struct DoctorResult: Decodable, Sendable, Equatable {
    var findings: [Finding]?
    var fixed: [String]?

    enum CodingKeys: String, CodingKey { case findings, fixed }
    init(findings: [Finding]?) { self.findings = findings }
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        findings = try? c.decodeIfPresent([Finding].self, forKey: .findings)
        fixed = try? c.decodeIfPresent([String].self, forKey: .fixed)
    }
}

struct Finding: Decodable, Sendable, Equatable {
    var level: FindingLevel
    var title: String?
    var detail: String?
    var fix: String?
}

struct ConfigResult: Decodable, Sendable {
    var path: String?
    var settings: GeneralSettings?
}

struct GeneralSettings: Decodable, Sendable, Equatable {
    var taxPercent: Double?
    var defaultMachine: String?
    var packages: [String]?
    var noOpenLinks: Bool?
    /// Runs on this Mac for each alert about a server or a service.
    var notifyCommand: String?
}

struct SSHConfigResult: Decodable, Sendable {
    var path: String?
    var included: Bool?
}

struct SkillResult: Decodable, Sendable {
    var installed: Bool?
    var agents: [String]?
}

struct CodeResult: Decodable, Sendable {
    var machine: String?
    var editor: String?
    var folder: String?
}

/// For a result whose shape the app does not need.
struct AnyResult: Decodable, Sendable {
    init(from decoder: Decoder) throws {}
}

// MARK: - Decoding

extension String {
    var nonEmpty: String? { isEmpty ? nil : self }
}

enum SalvoJSON {
    static func decoder() -> JSONDecoder {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        decoder.dateDecodingStrategy = .custom { decoder in
            let text = try decoder.singleValueContainer().decode(String.self)
            return parseDate(text) ?? .distantPast
        }
        return decoder
    }

    /// RFC 3339 with any number of fraction digits, or none.
    static func parseDate(_ text: String) -> Date? {
        var main = text
        var fraction = 0.0
        if let dot = text.firstIndex(of: ".") {
            var end = text.index(after: dot)
            while end < text.endIndex, text[end].isNumber { end = text.index(after: end) }
            fraction = Double("0" + text[dot..<end]) ?? 0
            main = String(text[..<dot]) + String(text[end...])
        }
        guard let date = try? Date(main, strategy: .iso8601) else { return nil }
        return date.addingTimeInterval(fraction)
    }
}

extension Date {
    /// The CLI is written in Go, where an unset time is year 1.
    var isSet: Bool { timeIntervalSince1970 > 0 }
}

extension Optional where Wrapped == Date {
    var ifSet: Date? {
        guard let self, self.isSet else { return nil }
        return self
    }
}
