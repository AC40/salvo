// Draws the Salvo app icon and writes the sizes of the asset catalog.
//
//   swift Tools/make-icon.swift Resources/Assets.xcassets/AppIcon.appiconset
//
// The idea: compute that appears when you need it and is gone when you do
// not. The bar is the volume, which stays. The block on it is the server:
// one corner of it is still arriving, or already leaving, as small tiles.
// The same mark, without the tiles, is the menu bar glyph.

import AppKit
import CoreGraphics
import Foundation

func color(_ hex: UInt32, _ alpha: CGFloat = 1) -> CGColor {
    CGColor(
        srgbRed: CGFloat((hex >> 16) & 0xFF) / 255,
        green: CGFloat((hex >> 8) & 0xFF) / 255,
        blue: CGFloat(hex & 0xFF) / 255,
        alpha: alpha
    )
}

/// `detail` false gives the small sizes a plain block: tiles of half a pixel only add noise.
func draw(size: Int, detail: Bool) -> CGImage {
    let side = CGFloat(size)
    let space = CGColorSpace(name: CGColorSpace.sRGB)!
    let context = CGContext(data: nil, width: size, height: size, bitsPerComponent: 8, bytesPerRow: 0, space: space, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
    context.interpolationQuality = .high
    // Top-left origin, like the design.
    context.translateBy(x: 0, y: side)
    context.scaleBy(x: 1, y: -1)

    // The plate: the macOS icon shape, 824 of 1024, with its shadow.
    let unit = side / 1024
    let plate = CGRect(x: 100 * unit, y: 100 * unit, width: 824 * unit, height: 824 * unit)
    let platePath = CGPath(roundedRect: plate, cornerWidth: 185 * unit, cornerHeight: 185 * unit, transform: nil)

    context.saveGState()
    context.setShadow(offset: CGSize(width: 0, height: -12 * unit), blur: 28 * unit, color: color(0x000000, 0.32))
    context.addPath(platePath)
    context.setFillColor(color(0x4338CA))
    context.fillPath()
    context.restoreGState()

    context.saveGState()
    context.addPath(platePath)
    context.clip()
    let ground = CGGradient(colorsSpace: space, colors: [color(0x6D6AF8), color(0x4F46E5), color(0x3127A8)] as CFArray, locations: [0, 0.45, 1])!
    context.drawLinearGradient(ground, start: CGPoint(x: plate.midX, y: plate.minY), end: CGPoint(x: plate.midX, y: plate.maxY), options: [])
    // A soft light from the top left.
    let light = CGGradient(colorsSpace: space, colors: [color(0xFFFFFF, 0.22), color(0xFFFFFF, 0)] as CFArray, locations: [0, 1])!
    context.drawRadialGradient(light, startCenter: CGPoint(x: plate.minX + plate.width * 0.22, y: plate.minY + plate.height * 0.1), startRadius: 0, endCenter: CGPoint(x: plate.minX + plate.width * 0.22, y: plate.minY + plate.height * 0.1), endRadius: plate.width * 0.85, options: [])
    // A hairline at the top edge, as on glass.
    context.addPath(CGPath(roundedRect: plate.insetBy(dx: 3 * unit, dy: 3 * unit), cornerWidth: 182 * unit, cornerHeight: 182 * unit, transform: nil))
    context.setStrokeColor(color(0xFFFFFF, 0.18))
    context.setLineWidth(3 * unit)
    context.strokePath()
    context.restoreGState()

    // The mark.
    let markWidth = plate.width * 0.58
    let left = plate.midX - markWidth / 2
    let barHeight = plate.height * 0.075
    let barTop = plate.minY + plate.height * 0.715
    let gap = plate.height * 0.055
    let blockHeight = plate.height * 0.36
    let block = CGRect(x: left, y: barTop - gap - blockHeight, width: markWidth, height: blockHeight)
    let bar = CGRect(x: left, y: barTop, width: markWidth, height: barHeight)

    // The volume: it stays.
    context.saveGState()
    context.setShadow(offset: CGSize(width: 0, height: -6 * unit), blur: 14 * unit, color: color(0x1E1B4B, 0.35))
    context.addPath(CGPath(roundedRect: bar, cornerWidth: barHeight / 2, cornerHeight: barHeight / 2, transform: nil))
    context.setFillColor(color(0xC7D2FE))
    context.fillPath()
    context.restoreGState()

    let corner = blockHeight * 0.2
    let blockPath = CGPath(roundedRect: block, cornerWidth: corner, cornerHeight: corner, transform: nil)

    if !detail {
        context.saveGState()
        context.setShadow(offset: CGSize(width: 0, height: -6 * unit), blur: 14 * unit, color: color(0x1E1B4B, 0.35))
        context.addPath(blockPath)
        context.setFillColor(color(0xFFFFFF))
        context.fillPath()
        context.restoreGState()
        return context.makeImage()!
    }

    // The server: a block of tiles. Near the top right corner the tiles
    // have come loose: they get smaller and fainter as they drift away.
    let columns = 16
    let rows = 8
    let cell = block.width / CGFloat(columns)
    let rowHeight = block.height / CGFloat(rows)
    let reach: CGFloat = 8.2          // how far the loose area goes, in cells
    var body = CGMutablePath()
    var loose: [(CGRect, CGFloat)] = []
    for row in 0..<rows {
        for column in 0..<columns {
            let fromRight = CGFloat(columns - 1 - column)
            let fromTop = CGFloat(row)
            let distance = (fromRight * fromRight * 0.8 + fromTop * fromTop * 2.1).squareRoot()
            let rect = CGRect(x: block.minX + CGFloat(column) * cell, y: block.minY + CGFloat(row) * rowHeight, width: cell, height: rowHeight)
            if distance >= reach {
                body.addRect(rect.insetBy(dx: -0.5 * unit, dy: -0.5 * unit))
            } else {
                // 0 at the corner, 1 where the solid part begins.
                let near = distance / reach
                // Far from the body, some tiles are gone already.
                let chance = (column * 7 + row * 13 + column * row * 3) % 10
                if near < 0.5, CGFloat(chance) / 10 > near * 1.7 + 0.12 { continue }
                let drift = (1 - near) * (1 - near)
                let scale = 0.30 + 0.64 * near
                let width = min(cell, rowHeight) * scale
                let center = CGPoint(
                    x: rect.midX + drift * cell * 3.4,
                    y: rect.midY - drift * rowHeight * 3.6
                )
                loose.append((CGRect(x: center.x - width / 2, y: center.y - width / 2, width: width, height: width), 0.22 + 0.78 * near))
            }
        }
    }

    context.saveGState()
    context.setShadow(offset: CGSize(width: 0, height: -6 * unit), blur: 14 * unit, color: color(0x1E1B4B, 0.35))
    context.beginTransparencyLayer(auxiliaryInfo: nil)
    context.addPath(blockPath)
    context.clip()
    context.addPath(body)
    context.setFillColor(color(0xFFFFFF))
    context.fillPath()
    context.endTransparencyLayer()
    context.restoreGState()

    for (rect, alpha) in loose {
        let radius = rect.width * 0.26
        context.addPath(CGPath(roundedRect: rect, cornerWidth: radius, cornerHeight: radius, transform: nil))
        context.setFillColor(color(0xFFFFFF, alpha))
        context.fillPath()
    }
    _ = body
    body = CGMutablePath()
    return context.makeImage()!
}

func write(_ image: CGImage, to url: URL) {
    let rep = NSBitmapImageRep(cgImage: image)
    try! rep.representation(using: .png, properties: [:])!.write(to: url)
}

let folder = URL(fileURLWithPath: CommandLine.arguments.count > 1 ? CommandLine.arguments[1] : ".")
try! FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)

// point size, scale
let entries: [(Int, Int)] = [(16, 1), (16, 2), (32, 1), (32, 2), (128, 1), (128, 2), (256, 1), (256, 2), (512, 1), (512, 2)]
var images: [[String: String]] = []
for (points, scale) in entries {
    let pixels = points * scale
    let name = "icon_\(points)x\(points)\(scale == 2 ? "@2x" : "").png"
    write(draw(size: pixels, detail: pixels >= 128), to: folder.appendingPathComponent(name))
    images.append(["idiom": "mac", "size": "\(points)x\(points)", "scale": "\(scale)x", "filename": name])
}
let contents: [String: Any] = ["images": images, "info": ["author": "xcode", "version": 1]]
try! JSONSerialization.data(withJSONObject: contents, options: [.prettyPrinted, .sortedKeys]).write(to: folder.appendingPathComponent("Contents.json"))
print("Wrote \(entries.count) sizes to \(folder.path)")
