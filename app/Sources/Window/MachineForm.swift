import SwiftUI

// The pieces that the new machine sheet, the setup and the machine's settings share.

/// The sizes side by side in one bar, each with its price, and one line about
/// the chosen one.
struct SizePicker: View {
    @Binding var selection: String
    /// The catalog's sizes. They show at once; prices come when `offers` loads.
    var sizes: [SizeSpec]
    var offers: [SizeOffer]?
    var currency: String?
    var error: CLIError?

    @Namespace private var space

    var body: some View {
        VStack(alignment: .leading, spacing: 9) {
            HStack(spacing: 2) {
                ForEach(sizes, id: \.name) { size in
                    SizeSegment(
                        size: size,
                        offer: offers?.first { $0.name == size.name },
                        pricesLoaded: offers != nil,
                        currency: currency,
                        isSelected: selection == size.name,
                        space: space
                    ) {
                        withAnimation(.smooth(duration: 0.2)) { selection = size.name }
                    }
                }
            }
            .padding(3)
            .background(Color.control, in: RoundedRectangle(cornerRadius: 11, style: .continuous))
            .accessibilityElement(children: .contain)
            .accessibilityLabel("Size")

            if let error {
                Notice(kind: .warning, message: "Salvo could not get today's prices.", hint: error.message, compact: true)
            } else {
                Text(caption)
                    .font(.small)
                    .monospacedDigit()
                    .foregroundStyle(Color.inkSecondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    /// "8 CPUs, 16 GB, for several agents, tests, a dev stack. About € 5 a month at 8\u{00A0}h a workday."
    private var caption: String {
        if selection.isEmpty { return "Choose a size." }
        guard let spec = sizes.first(where: { $0.name == selection }) else { return "A custom size: \(selection)." }
        let offer = offers?.first { $0.name == selection }
        var text = Format.shape(cpus: spec.cpus, memGb: spec.memGb)
        if let use = spec.for { text += ", for \(use)" }
        text += "."
        if let month = offer?.monthAt8h {
            text += " About \(Format.rough(month, offer?.pick?.currency ?? currency)) a month at 8\u{00A0}h a workday."
        }
        return text
    }
}

private struct SizeSegment: View {
    let size: SizeSpec
    let offer: SizeOffer?
    let pricesLoaded: Bool
    let currency: String?
    let isSelected: Bool
    let space: Namespace.ID
    let select: () -> Void

    var body: some View {
        let unavailable = pricesLoaded && (offer?.pick == nil || offer?.pick?.available == false)
        Button(action: select) {
            VStack(spacing: 2) {
                Text(size.name.uppercased())
                    .font(.system(size: 14, weight: .semibold))
                    .foregroundStyle(isSelected ? AnyShapeStyle(Color.salvoAccent) : AnyShapeStyle(.primary))
                Group {
                    if let hourly = offer?.hourlyWithTax {
                        Text(Format.hourly(hourly, offer?.pick?.currency ?? currency))
                    } else if unavailable {
                        Text("Not here")
                    } else {
                        Placeholder(width: 44, height: 9).padding(.vertical, 2)
                    }
                }
                .font(.caption)
                .monospacedDigit()
                .foregroundStyle(Color.inkSecondary)
            }
            .frame(maxWidth: .infinity)
            .frame(height: 46)
            .opacity(unavailable && !isSelected ? 0.6 : 1)
            .background { if isSelected { ChoiceLight(corner: 8).matchedGeometryEffect(id: "size", in: space) } }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(label)
        .accessibilityAddTraits(isSelected ? [.isSelected] : [])
        .help([Format.shape(cpus: size.cpus, memGb: size.memGb), size.for.map { "For \($0)" }].compactMap { $0 }.joined(separator: "\n"))
    }

    private var label: String {
        var text = "Size \(size.name), \(Format.shape(cpus: size.cpus, memGb: size.memGb))"
        if let hourly = offer?.hourlyWithTax {
            text += ", \(Format.hourly(hourly, offer?.pick?.currency ?? currency).replacingOccurrences(of: "/h", with: " per hour"))"
        }
        return text
    }
}

/// When the machine stops itself, as one value: after some idle minutes, or never.
struct IdleRuleMenu: View {
    @Binding var alwaysOn: Bool
    @Binding var minutes: Int

    var body: some View {
        // 0 stands for "never".
        let choice = Binding(
            get: { alwaysOn ? 0 : minutes },
            set: { value in
                if value > 0, value != minutes { minutes = value }
                if alwaysOn != (value == 0) { alwaysOn = value == 0 }
            }
        )
        let values = Array(Set([10, 15, 20, 30, 45, 60, 90, 120, minutes])).sorted() + [0]
        ValueMenu("Stops when idle", selection: choice, options: values) { value in
            value == 0 ? "Never" : "After \(value) minutes"
        }
        .help("At work means: a coding agent, an SSH session, a busy processor, or a job of salvo run.")
    }

    static func detail(alwaysOn: Bool) -> String {
        alwaysOn ? "It runs, and costs money, until you stop it." : "The server goes away. Your files stay."
    }
}

/// The tools of a machine as chips. What is part of every machine is one line.
struct ToolChips: View {
    @Binding var selection: Set<String>
    var catalog: Catalog?

    var body: some View {
        let tools = catalog?.tools ?? []
        let free = tools.filter { $0.builtIn != true }
        let fixed = tools.filter { $0.builtIn == true }
        VStack(alignment: .leading, spacing: 10) {
            if tools.isEmpty {
                Placeholder(width: 220, height: 12)
            }
            FlowLayout(spacing: 6) {
                ForEach(free) { tool in
                    Chip(title: tool.title ?? tool.id, brand: tool.id, isOn: isOn(tool))
                        .help(tool.summary ?? "")
                }
            }
            .accessibilityElement(children: .contain)
            .accessibilityLabel("Tools")
            if !fixed.isEmpty {
                Text("Always there: \(ListFormatter.localizedString(byJoining: fixed.map { $0.title ?? $0.id })).")
                    .font(.small)
                    .foregroundStyle(Color.inkSecondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    /// A tool brings the tools that it needs.
    private func isOn(_ tool: ToolSpec) -> Binding<Bool> {
        Binding(
            get: { selection.contains(tool.id) },
            set: { on in
                if on {
                    selection.formUnion([tool.id] + (tool.needs ?? []))
                } else {
                    selection.remove(tool.id)
                }
            }
        )
    }
}

/// The marks of the chosen tools in a line: a picture of what a machine has.
struct ToolMarks: View {
    var tools: [String]
    @Environment(AppModel.self) private var app

    var body: some View {
        HStack(spacing: 9) {
            ForEach(tools.filter { Brand.asset($0) != nil }, id: \.self) { tool in
                BrandMark(id: tool, size: 16)
                    .help(app.toolTitle(tool))
            }
        }
        .accessibilityElement()
        .accessibilityLabel("With \(ListFormatter.localizedString(byJoining: tools.map { app.toolTitle($0) }))")
    }
}
