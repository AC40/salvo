import AppKit
import SwiftUI

// The marks of other products: a coding agent, a tool, a cloud. Each one is
// the official mark of its maker, in its own colors, and it stands next to
// the product's name. The files are in Assets.xcassets/Brand.

enum Brand {
    /// The ids of the CLI (a tool, a kind of cloud) that have a mark.
    private static let known: Set<String> = [
        "claude", "codex", "opencode",
        "tailscale", "github",
        "t3", "rex", "herdr", "nomac", "docker",
        "node", "python", "bun", "go", "rust",
        "hetzner", "azure", "gcp",
    ]

    static func asset(_ id: String?) -> String? {
        guard let id, known.contains(id) else { return nil }
        return "Brand/\(id)"
    }

    /// For a product without a mark of its own.
    static func symbol(_ id: String?) -> String {
        id == "fake" ? "cloud" : "shippingbox"
    }
}

/// The mark of a product that Salvo knows. A product without a mark gets a
/// plain symbol in its place, so that a list keeps its column.
struct BrandMark: View {
    var id: String?
    var size: CGFloat = 14
    /// Not at work right now: the mark loses its color and steps back.
    var quiet = false

    var body: some View {
        Group {
            if let name = Brand.asset(id) {
                Image(name)
                    .resizable()
                    .interpolation(.high)
                    .aspectRatio(contentMode: .fit)
                    .saturation(quiet ? 0 : 1)
                    .opacity(quiet ? 0.5 : 1)
            } else {
                Image(systemName: Brand.symbol(id))
                    .font(.system(size: size * 0.8, weight: .medium))
                    .foregroundStyle(Color.inkSecondary)
                    .opacity(quiet ? 0.6 : 1)
            }
        }
        .frame(width: size, height: size)
        .accessibilityHidden(true)
    }
}

/// The icon of an app at a small size.
///
/// macOS keeps a separate, coarse drawing of every app icon for the small
/// sizes, and a view that scales an icon often takes that one. This draws the
/// large artwork down with care, once per size, for every screen density.
@MainActor
enum SmallIcon {
    private static var cache: [String: NSImage] = [:]

    /// The icon of the app at `url`.
    static func app(at url: URL, points: CGFloat) -> NSImage {
        cached("\(url.path)@\(points)") { render(NSWorkspace.shared.icon(forFile: url.path), points: points) }
    }

    /// The icon of Salvo itself.
    static func salvo(points: CGFloat) -> NSImage {
        cached("salvo@\(points)") { render(NSApp.applicationIconImage, points: points) }
    }

    private static func cached(_ key: String, _ make: () -> NSImage) -> NSImage {
        if let image = cache[key] { return image }
        let image = make()
        cache[key] = image
        return image
    }

    static func render(_ source: NSImage, points: CGFloat) -> NSImage {
        let result = NSImage(size: NSSize(width: points, height: points))
        let bitmaps = source.representations.filter { $0.pixelsWide > 0 }.sorted { $0.pixelsWide < $1.pixelsWide }
        for scale in [1, 2, 3] {
            let pixels = Int((points * CGFloat(scale)).rounded())
            guard let rep = NSBitmapImageRep(
                bitmapDataPlanes: nil,
                pixelsWide: pixels,
                pixelsHigh: pixels,
                bitsPerSample: 8,
                samplesPerPixel: 4,
                hasAlpha: true,
                isPlanar: false,
                colorSpaceName: .deviceRGB,
                bytesPerRow: 0,
                bitsPerPixel: 0
            ), let context = NSGraphicsContext(bitmapImageRep: rep) else { continue }
            let target = NSRect(x: 0, y: 0, width: pixels, height: pixels)
            NSGraphicsContext.saveGraphicsState()
            NSGraphicsContext.current = context
            context.imageInterpolation = .high
            // Artwork with four times the pixels gives a clean small picture.
            if let large = bitmaps.first(where: { $0.pixelsWide >= pixels * 4 }) ?? bitmaps.last {
                large.draw(in: target, from: .zero, operation: .copy, fraction: 1, respectFlipped: false, hints: [.interpolation: NSImageInterpolation.high.rawValue])
            } else {
                source.draw(in: target, from: .zero, operation: .copy, fraction: 1)
            }
            NSGraphicsContext.restoreGraphicsState()
            rep.size = NSSize(width: points, height: points)
            result.addRepresentation(rep)
        }
        return result
    }
}
