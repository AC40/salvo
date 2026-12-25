import Foundation
import Testing
@testable import Salvo

/// Every file in app/Fixtures decodes into its type.
///
/// The fixtures are recorded again whenever the CLI changes
/// (`scripts/fixtures.sh`), so these tests check what the app relies on: the
/// shape, the fields it needs, and the rules between them. They do not check
/// values that a new recording changes, such as a processor load, a count of
/// findings or the length of a step.
@Suite("Decoding the CLI's JSON")
struct DecodingTests {
    static let states: Set<MachineState> = [.off, .starting, .running, .stopping, .unreachable, .error]

    /// The rules that hold for a machine in any recording.
    static func check(_ machine: MachineView, _ source: String) {
        #expect(!machine.name.isEmpty, "\(source): a machine has a name")
        #expect(states.contains(machine.state), "\(source): \(machine.name) has a known state, not \(machine.state.rawValue)")
        #expect(!machine.summary.isEmpty, "\(source): \(machine.name) has a summary sentence")
        #expect(machine.config != nil, "\(source): \(machine.name) has its settings")
        #expect(machine.config?.size?.isEmpty == false)
        #expect((machine.hourly ?? 0) > 0, "\(source): \(machine.name) has a price")
        #expect(machine.currency?.isEmpty == false)
        #expect((machine.cpus ?? 0) > 0)
        if machine.state == .running {
            #expect(machine.server != nil, "\(source): a running machine has a server")
            #expect(machine.server?.created?.isSet == true)
            let status = machine.status
            #expect(status != nil, "\(source): a running machine has a status")
            #expect(status?.idle?.summary?.isEmpty == false)
            #expect(status?.idle?.policy != nil)
            #expect((status?.billing?.hourly ?? 0) > 0)
            #expect(status?.billing?.unit == "hour" || status?.billing?.unit == "second")
            #expect((status?.system?.cpus ?? 0) > 0)
            #expect((status?.system?.memTotalMb ?? 0) > 0)
            for sample in status?.history ?? [] {
                #expect(sample.t > 1_000_000_000)
                #expect((0...100).contains(sample.cpu ?? 0))
                #expect((0...100).contains(sample.mem ?? 0))
            }
            for tool in status?.tools ?? [] { #expect(!tool.id.isEmpty) }
        }
        if machine.state == .off {
            #expect(machine.server == nil, "\(source): a machine that is off has no server")
        }
    }

    /// The rules for a server that the user added with `salvo add`: it has
    /// no price, no size and no idle rule, and says where it runs.
    static func checkExisting(_ machine: MachineView, _ source: String) {
        #expect(!machine.name.isEmpty, "\(source): a machine has a name")
        #expect(machine.existing, "\(source): \(machine.name) is a server of the user's own")
        #expect(machine.providerKind == "existing")
        #expect(machine.providerTitle?.isEmpty == false, "\(source): the title names its cloud, or says Your server")
        #expect([.running, .unreachable].contains(machine.state), "\(source): an added server runs or does not answer, not \(machine.state.rawValue)")
        #expect(!machine.summary.isEmpty)
        let config = machine.config
        #expect(config != nil, "\(source): \(machine.name) has its settings")
        let existing = config?.existing
        #expect(existing != nil, "\(source): config.existing is there")
        #expect(existing?.sshHost?.isEmpty == false)
        #expect(existing?.address?.isEmpty == false)
        #expect(existing?.home?.isEmpty == false)
        #expect(existing?.found != nil, "\(source): the tools that were there before are known")
        #expect(config?.size?.isEmpty != false, "\(source): Salvo does not size a server of the user's own")
        #expect((config?.volumeGb ?? 0) == 0)
        #expect((config?.idleMinutes ?? 0) == 0)
        #expect(machine.hourly == nil, "\(source): no price")
        #expect(machine.currency == nil)
        #expect(machine.billingUnit == nil)
        #expect((machine.monthCost ?? 0) == 0)
        if machine.state == .running {
            #expect(machine.bootedAt != nil, "\(source): the boot time is there")
            #expect(machine.status?.idle?.policy?.never == true, "\(source): the agent never stops it")
            #expect(machine.status?.idle?.stopAt.ifSet == nil)
            #expect((machine.status?.system?.cpus ?? 0) > 0)
            #expect((machine.status?.system?.homeTotalGb ?? 0) > 0)
        }
        if machine.state == .unreachable {
            #expect(machine.hint?.isEmpty == false, "\(source): an unreachable server says what to check")
        }
    }

    static func check(_ session: SessionRecord?, _ source: String) {
        guard let session else { return }
        #expect(session.machine?.isEmpty == false, "\(source): a session names its machine")
        #expect(session.start?.isSet == true)
        #expect(session.end?.isSet == true)
        #expect((session.duration ?? -1) >= 0)
        #expect((session.cost ?? -1) >= 0)
        #expect(session.currency?.isEmpty == false)
        #expect(session.reason?.isEmpty == false)
    }

    static func check(_ tools: [ToolState]?, _ source: String) {
        #expect(tools?.isEmpty == false, "\(source): the tools are listed")
        for tool in tools ?? [] {
            #expect(!tool.id.isEmpty)
            #expect(tool.installed != nil)
        }
    }

    /// The events and the result of a recorded `salvo up`.
    static func checkUp(_ name: String) throws {
        var result: UpResult?
        var started: Set<String> = []
        var running: Set<String> = []
        var ended: [String] = []
        for line in try Fixture.lines(name) {
            switch try CLILineDecoder.decode(line, as: UpResult.self) {
            case .event(let event):
                #expect(result == nil, "\(name): the result is the last line")
                #expect(event.machine?.isEmpty == false)
                #expect(event.time?.isSet == true)
                guard let step = event.step else {
                    #expect([.note, .warn, .ready].contains(event.kind), "\(name): only notes, warnings and `ready` have no step")
                    #expect(event.detail?.isEmpty == false || event.kind == .ready)
                    continue
                }
                #expect(event.title?.isEmpty == false || event.kind == .log, "\(name): \(step) has a title")
                switch event.kind {
                case .stepStart:
                    started.insert(step)
                    running.insert(step)
                case .stepDone, .stepSkip, .stepFail:
                    #expect(started.contains(step), "\(name): \(step) ends after it started")
                    running.remove(step)
                    ended.append(step)
                    #expect((event.seconds ?? 0) >= 0)
                default:
                    break
                }
            case .result(let value):
                result = value
            default:
                Issue.record("\(name): a line that is no event and no result")
            }
        }
        #expect(running.isEmpty, "\(name): every step that started has ended")
        // The steps come in the order of docs/CLI-JSON.md. Steps that are not needed are absent.
        let order = ["look", "prepare", "image", "image.builder", "image.ssh", "image.agent", "image.recipe", "image.capture", "image.cleanup", "volume", "server", "ssh", "agent", "mount", "arm", "tools"]
        let known = ended.filter { order.contains($0) }
        #expect(known == order.filter { known.contains($0) }, "\(name): the steps are in the documented order")
        for must in ["look", "volume", "server", "ssh", "arm"] {
            #expect(ended.contains(must), "\(name): every start has the step \(must)")
        }
        let up = try #require(result, "\(name): there is a result line")
        let machine = try #require(up.machine)
        check(machine, name)
        #expect(machine.state == .running, "\(name): the result carries the machine as it is after the start")
        #expect(machine.status != nil)
        #expect(up.alreadyUp != nil)
        #expect((up.seconds ?? -1) >= 0)
        #expect(up.newVolume != nil)
    }

    static let decoders: [String: @Sendable (String) throws -> Void] = [
        "add-hosts.json": { name in
            let list: AddHostList = try Fixture.result(name)
            let hosts = list.hosts ?? []
            #expect(!hosts.isEmpty)
            #expect(Set(hosts.map(\.host)).count == hosts.count, "Hosts are unique.")
            for host in hosts {
                #expect(!host.host.isEmpty)
                #expect(host.name?.isEmpty == false, "\(host.host) has a suggested name")
                #expect(!host.target.isEmpty)
            }
            // The recording has a host that is added already, and some that are not.
            #expect(hosts.contains { $0.isAdded })
            #expect(hosts.contains { !$0.isAdded })
        },
        "add.ndjson": { name in
            var result: UpResult?
            var started: Set<String> = []
            var ended: [String] = []
            var notes = 0
            for line in try Fixture.lines(name) {
                switch try CLILineDecoder.decode(line, as: UpResult.self) {
                case .event(let event):
                    #expect(result == nil, "\(name): the result is the last line")
                    #expect(event.machine?.isEmpty == false)
                    guard let step = event.step else {
                        #expect([.note, .warn].contains(event.kind))
                        #expect(event.detail?.isEmpty == false)
                        notes += 1
                        continue
                    }
                    switch event.kind {
                    case .stepStart: started.insert(step)
                    case .stepDone, .stepSkip, .stepFail:
                        #expect(started.contains(step), "\(name): \(step) ends after it started")
                        ended.append(step)
                    default: break
                    }
                case .result(let value): result = value
                default: Issue.record("\(name): a line that is no event and no result")
                }
            }
            // The steps of `salvo add` in docs/CLI-JSON.md, in order; no image, volume or server.
            let order = ["probe", "key", "ssh", "agent", "attach", "tools"]
            #expect(ended == order.filter { ended.contains($0) }, "\(name): the steps are in the documented order")
            for must in ["probe", "key", "ssh"] { #expect(ended.contains(must)) }
            #expect(!ended.contains("server") && !ended.contains("volume"), "Salvo starts nothing")
            #expect(notes >= 1, "\(name): the note says which tools were there")
            let up = try #require(result)
            let machine = try #require(up.machine)
            checkExisting(machine, name)
            #expect(machine.state == .running)
            #expect(up.needLogin != nil)
            #expect(Set(up.needLogin ?? []) == Set(machine.openLogins.map(\.id)), "The open logins are the ones the status shows.")
        },
        "services.json": { name in
            let result: ServicesResult = try Fixture.result(name)
            #expect(result.alerts == true)
            #expect(result.services?.map(\.id) == ["tailscaled", "uptimekuma"])
            #expect(result.services?.map(\.state) == [.up, .down])
            #expect(result.services?.last?.detail == "failed with the exit code 1")
            #expect(result.services?.allSatisfy { $0.since != nil } == true)
        },
        "services-ls.json": { name in
            let result: AvailableServices = try Fixture.result(name)
            let services = result.available ?? []
            #expect(services.contains { $0.id == "docker:redis" && $0.own == true })
            #expect(services.contains { $0.id == "tailscaled" && $0.watched == true })
        },
        "ls-existing.json": { name in
            let list: MachineList = try Fixture.result(name)
            let machines = list.machines ?? []
            #expect(!machines.isEmpty)
            for machine in machines where machine.existing { checkExisting(machine, name) }
            for machine in machines where !machine.existing { check(machine, name) }
            #expect(machines.contains { $0.existing })
        },
        "catalog.json": { name in
            let catalog: Catalog = try Fixture.result(name)
            let providers = catalog.providers ?? []
            #expect(!providers.isEmpty)
            for provider in providers {
                #expect(!provider.kind.isEmpty)
                #expect(provider.title?.isEmpty == false)
                #expect(provider.tagline?.isEmpty == false)
                #expect(provider.setupSteps?.isEmpty == false)
                #expect(provider.setupUrl.flatMap { URL(string: $0) } != nil)
                #expect(provider.currency?.isEmpty == false)
                #expect(provider.defaultLocation?.isEmpty == false)
                #expect(provider.billing?.unit == "hour" || provider.billing?.unit == "second")
                for field in provider.fields ?? [] {
                    #expect(!field.key.isEmpty)
                    #expect(field.label?.isEmpty == false)
                }
                // The app sends at most one multi-line secret per provider on standard input.
                #expect((provider.fields ?? []).filter { $0.multiline == true }.count <= 1)
            }
            let tools = catalog.tools ?? []
            let groups = catalog.toolGroups ?? []
            #expect(!tools.isEmpty)
            #expect(!groups.isEmpty)
            for group in groups {
                #expect(!group.id.isEmpty, "A tool group has an id (lower case key).")
                #expect(!group.title.isEmpty)
            }
            for tool in tools {
                #expect(!tool.id.isEmpty)
                #expect(tool.title?.isEmpty == false)
                #expect(groups.contains { $0.id == tool.group }, "\(tool.id) is in a group that exists")
                for need in tool.needs ?? [] {
                    #expect(tools.contains { $0.id == need }, "\(tool.id) needs a tool that exists")
                }
                if tool.hasLogin == true { #expect(tool.loginTitle?.isEmpty == false) }
            }
            for id in catalog.defaultTools ?? [] {
                #expect(tools.contains { $0.id == id }, "The default tool \(id) is in the catalog.")
            }
            #expect(catalog.defaultTools?.isEmpty == false)
            let sizes = catalog.sizes ?? []
            #expect(!sizes.isEmpty)
            for size in sizes {
                #expect(!size.name.isEmpty)
                #expect((size.cpus ?? 0) > 0)
                #expect((size.memGb ?? 0) > 0)
            }
            let settable = catalog.settable ?? []
            for key in ["size", "idle", "always_on", "spot", "tools", "note"] {
                #expect(settable.contains { $0.key == key }, "The app edits \(key), so it must be settable.")
            }
            #expect(settable.allSatisfy { !$0.help.isEmpty })
            for login in catalog.detected ?? [] {
                #expect(providers.contains { $0.kind == login.kind })
                #expect(login.source?.isEmpty == false)
            }
            #expect(catalog.version?.isEmpty == false)
            #expect(catalog.secretsWhere?.isEmpty == false)
            #expect(catalog.sshIncluded != nil)
            #expect(catalog.skillInstalled != nil)
        },
        "config.json": { name in
            let config: ConfigResult = try Fixture.result(name)
            #expect(config.path?.isEmpty == false)
            #expect(config.settings != nil)
        },
        "cost.json": { name in
            let cost: CostSummary = try Fixture.result(name)
            #expect(cost.currency?.isEmpty == false)
            #expect(cost.from?.isSet == true)
            #expect(cost.to?.isSet == true)
            #expect((cost.total ?? -1) >= 0)
            #expect((cost.alwaysOn ?? -1) >= 0)
            #expect(cost.saved != nil)
            #expect(cost.sessions != nil)
            let days = cost.days ?? []
            #expect(days.count >= 28, "One entry per day of the period.")
            #expect(days.allSatisfy { $0.date != nil }, "Every day parses as a date.")
            #expect(days.map(\.day) == days.map(\.day).sorted(), "The days are in order.")
            for machine in cost.machines ?? [] {
                #expect(!machine.name.isEmpty)
                #expect((machine.total ?? -1) >= 0)
            }
            for session in cost.recent ?? [] {
                check(session, name)
                #expect(session.costWithTax != nil, "Sessions in `salvo cost` carry the cost with tax.")
            }
            let month = try #require(cost.month, "The current calendar month is there.")
            #expect(month.name?.isEmpty == false)
            #expect((month.total ?? -1) >= 0)
            #expect(month.saved != nil)
            #expect(month.sessions != nil)
        },
        "doctor.json": { name in
            let doctor: DoctorResult = try Fixture.result(name)
            let findings = doctor.findings ?? []
            #expect(!findings.isEmpty)
            for finding in findings {
                #expect([.ok, .warn, .fail].contains(finding.level), "A known level, not \(finding.level.rawValue).")
                #expect(finding.title?.isEmpty == false)
            }
        },
        "doctor-fix.json": { name in
            let doctor: DoctorResult = try Fixture.result(name)
            #expect(doctor.findings?.isEmpty == false)
            let fixed = try #require(doctor.fixed, "`fixed` is a list of sentences.")
            #expect(!fixed.isEmpty)
            #expect(fixed.allSatisfy { !$0.isEmpty })
        },
        "down.ndjson": { name in
            var steps: [String] = []
            var result: DownResult?
            for line in try Fixture.lines(name) {
                switch try CLILineDecoder.decode(line, as: DownResult.self) {
                case .event(let event):
                    if event.kind == .stepDone, let step = event.step { steps.append(step) }
                case .result(let value): result = value
                default: Issue.record("\(name): a line that is no event and no result")
                }
            }
            let down = try #require(result)
            #expect(down.machine?.isEmpty == false)
            #expect(down.wasOff != nil)
            if down.wasOff == true {
                #expect(steps.isEmpty)
            } else {
                // A real stop has its two steps, in order, and a session record.
                #expect(steps == ["stop", "delete"])
                check(down.session, name)
                #expect(down.session != nil)
            }
        },
        "error.err.json": { name in
            let error = CLIError.parse(standardError: try Fixture.data(name), exitCode: 1)
            #expect(!error.message.isEmpty)
            #expect(error.code == .none)
        },
        "error-busy.err.json": { name in
            let error = CLIError.parse(standardError: try Fixture.data(name), exitCode: 1)
            #expect(!error.message.isEmpty)
            #expect(error.code == .busy, "The app offers Stop Anyway by this code, not by the text.")
        },
        "error-off.err.json": { name in
            let error = CLIError.parse(standardError: try Fixture.data(name), exitCode: 1)
            #expect(!error.message.isEmpty)
            #expect(error.code == .off)
        },
        "keep.json": { name in
            let keep: KeepResult = try Fixture.result(name)
            #expect(keep.machine?.isEmpty == false)
            #expect(keep.keep?.isEmpty == false)
        },
        "login.ndjson": { name in
            var open: String?
            var finished: [String] = []
            var result: ToolsResult?
            for line in try Fixture.lines(name) {
                switch try CLILineDecoder.decode(line, as: ToolsResult.self) {
                case .login(let event):
                    let tool = try #require(event.tool?.nonEmpty)
                    switch event.kind {
                    case .start:
                        #expect(open == nil, "One login at a time.")
                        #expect(event.title?.isEmpty == false)
                        open = tool
                    case .output:
                        #expect(open == tool)
                        #expect(event.text?.isEmpty == false)
                    case .link:
                        #expect(open == tool)
                        #expect(event.url.flatMap { URL(string: $0) } != nil)
                    case .done, .failed:
                        #expect(open == tool)
                        open = nil
                        finished.append(tool)
                    case .skipped:
                        finished.append(tool)
                    default:
                        Issue.record("\(name): a login kind that the app does not know: \(event.kind.rawValue)")
                    }
                case .result(let value): result = value
                default: Issue.record("\(name): a line that is no login step and no result")
                }
            }
            #expect(open == nil)
            #expect(!finished.isEmpty)
            check(try #require(result).tools, name)
        },
        "ls-empty.json": { name in
            let list: MachineList = try Fixture.result(name)
            #expect(list.machines?.isEmpty == true)
        },
        "ls.json": { name in
            let list: MachineList = try Fixture.result(name)
            let machines = list.machines ?? []
            #expect(!machines.isEmpty)
            #expect(Set(machines.map(\.name)).count == machines.count, "Names are unique.")
            #expect(machines.filter(\.isDefault).count <= 1)
            for machine in machines { check(machine, name) }
            // The recording has a machine that runs and one that is off: the app shows both.
            #expect(machines.contains { $0.state == .running })
            #expect(machines.contains { $0.state == .off })
        },
        "new.json": { name in
            let change: MachineChange = try Fixture.result(name)
            #expect(change.name?.isEmpty == false)
            #expect(change.config?.size?.isEmpty == false)
            #expect(change.config?.provider?.isEmpty == false)
        },
        "provider-add.json": { name in
            let added: ProviderAddResult = try Fixture.result(name)
            #expect(added.name?.isEmpty == false)
            #expect(added.kind?.isEmpty == false)
            #expect(added.location?.isEmpty == false)
        },
        "provider-locations.json": { name in
            let result: LocationsResult = try Fixture.result(name)
            let locations = result.locations ?? []
            #expect(!locations.isEmpty)
            #expect(locations.allSatisfy { !$0.id.isEmpty && !$0.label.isEmpty })
        },
        "provider-ls.json": { name in
            let list: ProviderList = try Fixture.result(name)
            let accounts = list.providers ?? []
            #expect(!accounts.isEmpty)
            #expect(accounts.allSatisfy { !$0.name.isEmpty && $0.kind?.isEmpty == false })
        },
        "set.json": { name in
            let change: MachineChange = try Fixture.result(name)
            #expect(change.name?.isEmpty == false)
            #expect(change.config != nil)
        },
        "sizes.json": { name in
            let sizes: SizesResult = try Fixture.result(name)
            let offers = sizes.sizes ?? []
            #expect(!offers.isEmpty)
            for offer in offers {
                #expect(!offer.name.isEmpty)
                guard offer.pick != nil else { continue }
                let hourly = try #require(offer.hourlyWithTax)
                let month = try #require(offer.monthAt8h, "`month_at_8h` decodes (its key has a digit).")
                let always = try #require(offer.monthAlwaysOn)
                #expect(hourly > 0)
                #expect(month > hourly)
                #expect(always > month, "Always on costs more than 8 h on 22 days.")
                #expect(offer.pick?.type?.isEmpty == false)
            }
            // A bigger size never costs less.
            let prices = offers.compactMap(\.hourlyWithTax)
            #expect(prices == prices.sorted())
        },
        "skill.json": { name in
            let skill: SkillResult = try Fixture.result(name)
            #expect(skill.installed != nil)
        },
        "ssh-config.json": { name in
            let result: SSHConfigResult = try Fixture.result(name)
            #expect(result.path?.isEmpty == false)
            #expect(result.included != nil)
        },
        "status.json": { name in
            let machine: MachineView = try Fixture.result(name)
            check(machine, name)
            check(machine.status?.tools, name)
        },
        "tools.json": { name in
            let tools: ToolsResult = try Fixture.result(name)
            #expect(tools.machine?.isEmpty == false)
            check(tools.tools, name)
        },
        "up-logins-open.ndjson": { name in
            try checkUp(name)
            let up: UpResult = try Fixture.result(name)
            let open = up.needLogin ?? []
            #expect(!open.isEmpty, "This recording has open logins.")
            // The tools with an open login are the ones that say so in the status.
            #expect(Set(open) == Set((up.machine?.openLogins ?? []).map(\.id)))
        },
        "up.ndjson": { name in
            try checkUp(name)
            let up: UpResult = try Fixture.result(name)
            #expect((up.needLogin ?? []).isEmpty)
        },
        "watch.ndjson": { name in
            var frames = 0
            for line in try Fixture.lines(name) {
                guard case .frame(let frame) = try CLILineDecoder.decode(line, as: AnyResult.self) else {
                    Issue.record("A line of \(name) is not a watch frame")
                    continue
                }
                frames += 1
                #expect(frame.time?.isSet == true)
                for machine in frame.machines {
                    #expect(!machine.name.isEmpty)
                    #expect(states.contains(machine.state))
                    if let op = machine.op {
                        #expect(op.kind == "up" || op.kind == "down")
                        #expect(op.started?.isSet == true)
                    }
                }
            }
            #expect(frames >= 1)
        },
    ]

    @Test("Every fixture decodes", arguments: Fixture.all)
    func fixture(_ name: String) throws {
        if let decode = Self.decoders[name] {
            try decode(name)
            return
        }
        // A fixture that is newer than this test: every line must still be a
        // line that the app knows, or the error line.
        if name.contains(".err.") {
            let error = CLIError.parse(standardError: try Fixture.data(name), exitCode: 1)
            #expect(!error.message.isEmpty)
            return
        }
        for line in try Fixture.lines(name) {
            if case .other = try CLILineDecoder.decode(line, as: AnyResult.self) {
                Issue.record("A line of \(name) is not an event, a result, a login step or a watch frame.")
            }
        }
    }

    @Test("The fixture folder is found and complete")
    func folder() {
        for name in Self.decoders.keys {
            #expect(Fixture.all.contains(name), "The fixture \(name) is gone.")
        }
    }

    @Test("Unknown fields and unknown enum values do not break decoding")
    func tolerance() throws {
        let line = Data(#"{"result":{"machines":[{"name":"x","state":"hibernating","brand_new":{"a":[1,2]},"status":{"idle":{"reasons":null,"shiny":true},"history":null},"config":{"tools":null}}],"extra":1}}"#.utf8)
        guard case .result(let list) = try CLILineDecoder.decode(line, as: MachineList.self) else {
            Issue.record("No result")
            return
        }
        let machine = try #require(list.machines?.first)
        #expect(machine.state.rawValue == "hibernating")
        #expect(!machine.state.isKnown)
        #expect(machine.summary == "")
        #expect(machine.status?.idle?.reasons == nil)
        #expect(machine.isDefault == false)
    }

    @Test("A server of the user's own: the flag, config.existing, and an older CLI")
    func existingFlag() throws {
        // The flag alone, the kind alone, and config.existing alone each say so.
        let lines = [
            #"{"result":{"machines":[{"name":"a","existing":true}]}}"#,
            #"{"result":{"machines":[{"name":"b","provider_kind":"existing"}]}}"#,
            #"{"result":{"machines":[{"name":"c","config":{"existing":{"ssh_host":"c"}}}]}}"#,
            #"{"result":{"machines":[{"name":"d","provider_kind":"hetzner","config":{"size":"m"}}]}}"#,
        ]
        let expected = [true, true, true, false]
        for (line, existing) in zip(lines, expected) {
            guard case .result(let list) = try CLILineDecoder.decode(Data(line.utf8), as: MachineList.self) else {
                Issue.record("No result")
                continue
            }
            #expect(list.machines?.first?.existing == existing, "\(line)")
        }
        // A wrong type in one field keeps the rest of the config.
        let odd = #"{"result":{"machines":[{"name":"e","config":{"size":"m","volume_gb":"forty","existing":{"ssh_host":"e","found":["git"]}}}]}}"#
        guard case .result(let list) = try CLILineDecoder.decode(Data(odd.utf8), as: MachineList.self) else {
            Issue.record("No result")
            return
        }
        let config = try #require(list.machines?.first?.config)
        #expect(config.size == "m")
        #expect(config.volumeGb == nil)
        #expect(config.existing?.found == ["git"])
        // `salvo rm` of an added server.
        guard case .result(let removed) = try CLILineDecoder.decode(Data(#"{"result":{"removed":"lab","existing":true}}"#.utf8), as: RemoveResult.self) else {
            Issue.record("No result")
            return
        }
        #expect(removed.removed == "lab")
        #expect(removed.existing == true)
    }

    @Test("The catalog's keys in both spellings")
    func catalogKeys() throws {
        let lower = Data(#"{"result":{"tool_groups":[{"id":"a","title":"A"}],"settable":[{"key":"size","help":"h"}]}}"#.utf8)
        let upper = Data(#"{"result":{"tool_groups":[{"ID":"a","Title":"A"}],"settable":[{"Key":"size","Help":"h"}]}}"#.utf8)
        for line in [lower, upper] {
            guard case .result(let catalog) = try CLILineDecoder.decode(line, as: Catalog.self) else {
                Issue.record("No result")
                continue
            }
            #expect(catalog.toolGroups == [ToolGroup(id: "a", title: "A")])
            #expect(catalog.settable?.first?.key == "size")
            #expect(catalog.settable?.first?.help == "h")
        }
    }

    @Test("An event with an unknown kind still decodes")
    func unknownEvent() throws {
        let line = Data(#"{"event":{"kind":"sparkle","machine":"studio","detail":"new"}}"#.utf8)
        guard case .event(let event) = try CLILineDecoder.decode(line, as: AnyResult.self) else {
            Issue.record("No event")
            return
        }
        #expect(event.kind.rawValue == "sparkle")
    }

    @Test("The error line: message, hint and code")
    func errorCodes() {
        func parse(_ text: String) -> CLIError { CLIError.parse(standardError: Data(text.utf8), exitCode: 1) }
        let busy = parse(#"{"error":{"code":"busy","hint":"Wait.","message":"dev is working."}}"#)
        #expect(busy == CLIError(message: "dev is working.", hint: "Wait.", exitCode: 1, code: .busy))
        #expect(parse(#"{"error":{"code":"ssh_not_included","message":"m"}}"#).code == .sshNotIncluded)
        #expect(parse(#"{"error":{"code":"sold_out","message":"m"}}"#).code == .soldOut)
        #expect(parse(#"{"error":{"code":"off","message":"m"}}"#).code == .off)
        // An older CLI has no code; a newer one may have codes that this app does not know.
        #expect(parse(#"{"error":{"message":"m","hint":"stop anyway: salvo down dev --force"}}"#).code == .none)
        #expect(parse(#"{"error":{"code":"moon_phase","message":"m"}}"#).code.rawValue == "moon_phase")
    }

    @Test("Times with and without fractions of a second")
    func dates() throws {
        let plain = try #require(SalvoJSON.parseDate("2026-12-16T00:34:58Z"))
        let micro = try #require(SalvoJSON.parseDate("2026-12-16T00:34:58.008174Z"))
        let offset = try #require(SalvoJSON.parseDate("2026-12-16T01:34:58.25775+01:00"))
        let nano = try #require(SalvoJSON.parseDate("2026-12-16T01:34:58.123456789+01:00"))
        #expect(abs(micro.timeIntervalSince(plain) - 0.008174) < 0.0001)
        #expect(abs(offset.timeIntervalSince(plain) - 0.25775) < 0.0001)
        #expect(abs(nano.timeIntervalSince(plain) - 0.123456789) < 0.0001)
        let zero = try #require(SalvoJSON.parseDate("0001-01-01T00:00:00Z"))
        #expect(!zero.isSet)
        #expect(SalvoJSON.parseDate("yesterday") == nil)
    }

    @Test("An agent's project is a short name, not a path")
    func projectNames() {
        #expect(Format.projectName("~/.t3/worktrees/example.com/t3-823fa1f1-1cd1cec4f917fb8c") == "example.com")
        #expect(Format.projectName("~/dev/salvo/.claude/worktrees/fix-cost") == "salvo")
        #expect(Format.projectName("~/dev/storefront") == "storefront")
        #expect(Format.projectName(nil) == "")
    }

    @Test("Money and time read like the CLI")
    func formats() {
        #expect(Format.money(5.8226, "EUR") == "€ 5.82")
        #expect(Format.hourly(0.02975, "EUR") == "€ 0.030/h")
        #expect(Format.hourly(0.112, "USD") == "$ 0.112/h")
        #expect(Format.rough(5.24, "EUR") == "€ 5")
        #expect(Format.shape(cpus: 8, memGb: 16) == "8 CPUs, 16 GB")
        #expect(Format.duration(7320) == "2 h 2 min")
        #expect(Format.duration(840) == "14 min")
        #expect(Format.stopwatch(42) == "0:42")
        #expect(Format.stopwatch(3910) == "1:05:10")
        #expect(Format.idleMinutes(in: "idle 30 min") == 30)
        #expect(Format.idleMinutes(in: "salvo down") == nil)
        let now = Date(timeIntervalSince1970: 1_000_000)
        #expect(Format.until(now.addingTimeInterval(12 * 60), from: now) == "in 12 min")
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .current
        let early = calendar.date(from: DateComponents(year: 2026, month: 12, day: 16, hour: 2, minute: 7))!
        #expect(Format.clock(early) == "02:07", "The same form as in the CLI's sentences.")
    }
}
