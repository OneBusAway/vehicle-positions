import CoreGraphics
import SwiftUI
import Testing
@testable import VehicleTracker

/// Settings' readiness line, drawn as the header draws it: right to left it
/// runs the other way, from the phone at the right edge to the riders at the
/// left, as the header's words read.
@MainActor @Suite struct ReadinessLineTests {
    static let size = CGSize(width: 390, height: 80)

    /// The line's pixels, one point to a pixel, as RGBA, with precise location
    /// off so it is solid behind the vehicle and dashed ahead of it.
    func pixels(_ direction: LayoutDirection) throws -> [UInt8] {
        let line = ReadinessLine(readiness: Readiness(access: .approximateOnly, waiting: 0),
                                 geometry: LineGeometry(width: Self.size.width, stops: 3), position: 1, arrivals: 0,
                                 content: .primary, showsSymbols: false, fold: HeaderFold())
            .frame(width: Self.size.width, height: Self.size.height, alignment: .bottom)
            .environment(\.layoutDirection, direction)
            .environment(\.colorScheme, .light)
        let renderer = ImageRenderer(content: line)
        renderer.scale = 1
        let image = try #require(renderer.cgImage)
        let width = image.width, height = image.height
        try #require(width == Int(Self.size.width) && height == Int(Self.size.height))
        var data = [UInt8](repeating: 0, count: width * height * 4)
        let drawn = data.withUnsafeMutableBytes { buffer in
            guard let context = CGContext(data: buffer.baseAddress, width: width, height: height, bitsPerComponent: 8,
                                          bytesPerRow: width * 4, space: CGColorSpaceCreateDeviceRGB(),
                                          bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else { return false }
            context.draw(image, in: CGRect(x: 0, y: 0, width: width, height: height))
            return true
        }
        try #require(drawn)
        return data
    }

    @Test func rightToLeftTheLineIsTheMirrorOfLeftToRight() throws {
        let leftToRight = try pixels(.leftToRight)
        let rightToLeft = try pixels(.rightToLeft)
        let width = Int(Self.size.width), height = Int(Self.size.height)
        var drawn = 0, unlike = 0
        for y in 0..<height {
            for x in 0..<width {
                let a = (y * width + x) * 4, b = (y * width + (width - 1 - x)) * 4
                if leftToRight[a + 3] > 0 { drawn += 1 }
                if (0..<4).contains(where: { abs(Int(leftToRight[a + $0]) - Int(rightToLeft[b + $0])) > 40 }) { unlike += 1 }
            }
        }
        try #require(drawn > 1000, "the line is drawn")
        #expect(unlike * 50 < drawn, "\(unlike) of \(drawn) drawn pixels are not where the mirror has them")
    }
}
