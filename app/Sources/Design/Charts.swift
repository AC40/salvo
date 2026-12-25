import SwiftUI

// Each chart shows one series, so there is no legend and one hue: the accent.
// The app draws them itself: a line and an area, or bars, are a few paths, and
// the charts of the system cost a framework and a slow first drawing. The
// value under the pointer shows in a small card.

/// A percent value over the last hour: processors, or memory. No axis: the
/// number beside the title says how it is now, the pointer says the rest.
struct HistoryChart: View {
    struct Point: Equatable {
        var date: Date
        var value: Double
        var active: Bool
    }

    var points: [Point]
    var label: String

    @State private var hover: Int?

    var body: some View {
        GeometryReader { geometry in
            let size = geometry.size
            ZStack(alignment: .topLeading) {
                Sparkline(values: points.map(\.value), color: .salvoAccent, lineWidth: 1.75)
                if let hover, points.indices.contains(hover) {
                    let point = points[hover]
                    let spot = Sparkline.position(of: hover, in: points.map(\.value), ceiling: 100, size: size)
                    Rectangle()
                        .fill(Color.hairline)
                        .frame(width: 1, height: size.height)
                        .offset(x: spot.x - 0.5)
                    Circle()
                        .fill(Color.salvoAccent)
                        .stroke(Color.surface, lineWidth: 2)
                        .frame(width: 8, height: 8)
                        .position(spot)
                    ChartTooltip(title: Format.clock(point.date), value: Format.percent(point.value), detail: point.active ? "At work" : nil)
                        .fixedSize()
                        .modifier(BesidePointer(x: spot.x, width: size.width))
                }
            }
            .contentShape(Rectangle())
            .onContinuousHover { phase in
                switch phase {
                case .active(let location):
                    guard points.count > 1 else { return }
                    let step = size.width / CGFloat(points.count - 1)
                    hover = min(max(Int((location.x / max(step, 0.1)).rounded()), 0), points.count - 1)
                case .ended:
                    hover = nil
                }
            }
        }
        .accessibilityElement()
        .accessibilityLabel("\(label) over the last hour")
        .accessibilityValue(summary)
    }

    private var summary: String {
        guard let last = points.last else { return "No data yet" }
        let peak = points.map(\.value).max() ?? last.value
        return "Now \(Format.percent(last.value)), highest \(Format.percent(peak))"
    }
}

/// What the machines cost per day.
struct DailyCostChart: View {
    var days: [DayCost]
    var currency: String?

    @State private var hover: Int?

    var body: some View {
        let top = max(0.01, days.compactMap(\.total).max() ?? 0)
        VStack(spacing: 8) {
            GeometryReader { geometry in
                let slot = geometry.size.width / CGFloat(max(days.count, 1))
                let height = geometry.size.height
                ZStack(alignment: .topLeading) {
                    HStack(alignment: .bottom, spacing: 0) {
                        ForEach(Array(days.enumerated()), id: \.offset) { index, day in
                            let total = day.total ?? 0
                            RoundedRectangle(cornerRadius: 3, style: .continuous)
                                .fill(total > 0 ? AnyShapeStyle(Color.salvoAccent.opacity(hover == nil || hover == index ? 1 : 0.4)) : AnyShapeStyle(Color.control))
                                .frame(width: max(2, slot * 0.66), height: total > 0 ? max(4, height * total / top) : 3)
                                .frame(width: slot, height: height, alignment: .bottom)
                        }
                    }
                    if let hover, days.indices.contains(hover) {
                        let day = days[hover]
                        ChartTooltip(
                            title: day.date?.formatted(.dateTime.weekday(.abbreviated).day().month(.abbreviated)) ?? "",
                            value: Format.money(day.total, currency),
                            detail: (day.hours ?? 0) > 0 ? "\(Format.gb(day.hours ?? 0)) paid hours" : "No machine ran"
                        )
                        .fixedSize()
                        .modifier(BesidePointer(x: (CGFloat(hover) + 0.5) * slot, width: geometry.size.width))
                    }
                }
                .contentShape(Rectangle())
                .onContinuousHover { phase in
                    switch phase {
                    case .active(let location):
                        let index = Int(location.x / max(slot, 0.1))
                        hover = days.indices.contains(index) ? index : nil
                    case .ended:
                        hover = nil
                    }
                }
            }
            HStack {
                Text(days.first?.date.map(label) ?? "")
                Spacer()
                Text("Highest day \(Format.money(days.compactMap(\.total).max(), currency))").monospacedDigit()
                Spacer()
                Text(days.last?.date.map(label) ?? "")
            }
            .font(.caption)
            .foregroundStyle(Color.inkTertiary)
        }
        .accessibilityElement()
        .accessibilityLabel("Cost per day over the last \(days.count) days")
        .accessibilityValue("Highest day \(Format.money(days.compactMap(\.total).max(), currency))")
    }

    private func label(_ date: Date) -> String {
        date.formatted(.dateTime.day().month(.abbreviated))
    }
}

/// Puts the card of a value next to the pointer, on the side that has room.
private struct BesidePointer: ViewModifier {
    var x: CGFloat
    var width: CGFloat

    func body(content: Content) -> some View {
        let left = x > width / 2
        content
            .frame(width: width, alignment: left ? .trailing : .leading)
            .offset(x: left ? x - width - 10 : x + 10)
            .allowsHitTesting(false)
    }
}

private struct ChartTooltip: View {
    var title: String
    var value: String
    var detail: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 1) {
            HStack(spacing: 6) {
                Text(value).font(.system(size: 12, weight: .semibold))
                Text(title).font(.caption).foregroundStyle(Color.inkSecondary)
            }
            if let detail {
                Text(detail).font(.caption).foregroundStyle(Color.inkSecondary)
            }
        }
        .monospacedDigit()
        .padding(.horizontal, 9)
        .padding(.vertical, 6)
        .background(Color.surface, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
        .overlay(RoundedRectangle(cornerRadius: 8, style: .continuous).strokeBorder(Color.hairline, lineWidth: 1))
        .shadow(color: .black.opacity(0.12), radius: 6, y: 2)
    }
}
