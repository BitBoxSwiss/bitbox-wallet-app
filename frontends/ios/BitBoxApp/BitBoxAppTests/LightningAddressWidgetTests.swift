import CoreImage
import SwiftUI
import Vision
import XCTest

@MainActor
final class LightningAddressWidgetTests: XCTestCase {
    private let longestAddress = String(repeating: "w", count: 64) + "@bitbox.cash"

    // Four opaque white modules must surround the symbol, including its corners.
    func testQRCodeQuietZone() throws {
        for address in ["alice@bitbox.cash", longestAddress] {
            let image = try XCTUnwrap(LightningAddressQRCode.image(for: address))
            let pixels = try rgba(image)
            let border = 4 * 8
            var whiteBorder = true
            for y in 0..<image.height {
                for x in 0..<image.width where x < border || y < border || x >= image.width - border || y >= image.height - border {
                    let offset = (y * image.width + x) * 4
                    whiteBorder = whiteBorder && pixels[offset..<offset + 4].allSatisfy { $0 == 255 }
                }
            }
            XCTAssertTrue(whiteBorder)
            XCTAssertEqual(pixels[(border * image.width + border) * 4], 0)
        }
    }

    // Dense, maximum-length addresses must remain scannable at normal text size on iPhone 15 Pro.
    func testRenderedSmallWidget() throws {
        for scheme in [ColorScheme.light, .dark] {
            for address in ["alice@bitbox.cash", longestAddress] {
                let image = try render(address: address, size: CGSize(width: 170, height: 170), type: .large, scheme: scheme)
                try assertReceivingLayout(image, address: address, type: .large, scheme: scheme)
            }
        }
    }

    // Large Dynamic Type must use a prompt instead of shrinking the QR; a larger widget can show it.
    func testAccessibilityLayout() throws {
        let small = try render(address: longestAddress, size: CGSize(width: 158, height: 158), type: .accessibility3, scheme: .dark)
        XCTAssertTrue(try codes(in: small).isEmpty)
        XCTAssertTrue(try text(in: small).replacingOccurrences(of: " ", with: "").replacingOccurrences(of: "-", with: "").contains("OpenBitBoxApp"))
        let large = try render(address: longestAddress, size: CGSize(width: 338, height: 354), type: .accessibility3, scheme: .dark)
        try assertReceivingLayout(large, address: longestAddress, type: .accessibility3, scheme: .dark)
    }

    // Setup remains an explicit text state without a receiving QR, including at accessibility sizes.
    func testSetupLayout() throws {
        for type in [DynamicTypeSize.large, .accessibility5] {
            let image = try render(address: nil, size: CGSize(width: 158, height: 158), type: type, scheme: .dark)
            XCTAssertTrue(try codes(in: image).isEmpty)
            let prompt = try text(in: image)
            XCTAssertTrue(prompt.replacingOccurrences(of: " ", with: "").replacingOccurrences(of: "-", with: "").contains("OpenBitBoxApp"), prompt)
            XCTAssertFalse(prompt.contains("…") || prompt.contains("..."), prompt)
            if type == .large {
                XCTAssertTrue(prompt.contains("set up your Lightning address"), prompt)
            }
        }
    }

    private func render(address: String?, size: CGSize, type: DynamicTypeSize, scheme: ColorScheme) throws -> CGImage {
        let renderer = ImageRenderer(content: LightningAddressWidgetContent(address: address)
            .frame(width: size.width, height: size.height)
            .background(background(scheme))
            .environment(\.dynamicTypeSize, type)
            .environment(\.colorScheme, scheme)
            .environment(\.locale, Locale(identifier: "en")))
        renderer.scale = 3
        let image = try XCTUnwrap(renderer.cgImage)
        let attachment = XCTAttachment(image: UIImage(cgImage: image))
        attachment.name = "\(address?.count ?? 0)-\(Int(size.width))-\(type)-\(scheme)"
        attachment.lifetime = .keepAlways
        add(attachment)
        return image
    }

    private func background(_ scheme: ColorScheme) -> Color {
        scheme == .dark ? Color(white: 28.0 / 255) : Color(red: 242.0 / 255, green: 242.0 / 255, blue: 247.0 / 255)
    }

    private func assertReceivingLayout(_ image: CGImage, address: String, type: DynamicTypeSize, scheme: ColorScheme, file: StaticString = #filePath, line: UInt = #line) throws {
        XCTAssertEqual(try codes(in: image).map(\.messageString), [address], file: file, line: line)
        let pixels = try rgba(image)
        // The QR is the only opaque white square. Locate it in the final scaled rendering.
        var runs: [(x: Int, y: Int, width: Int)] = []
        for y in 0..<image.height {
            var start = 0
            for x in 0...image.width {
                let offset = (y * image.width + x) * 4
                if x == image.width || pixels[offset..<offset + 4].contains(where: { $0 != 255 }) {
                    if x - start >= 80 * 3 - 1 { runs.append((start, y, x - start)) }
                    start = x + 1
                }
            }
        }
        let width = try XCTUnwrap(runs.map(\.width).max(), file: file, line: line)
        let top = try XCTUnwrap(runs.first(where: { $0.width == width }), file: file, line: line)
        let bottom = try XCTUnwrap(runs.last(where: { $0.width == width }), file: file, line: line)
        XCTAssertLessThanOrEqual(abs(bottom.y - top.y + 1 - width), 1, file: file, line: line)
        let encoded = try XCTUnwrap(LightningAddressQRCode.image(for: address))
        let margin = Int(Double(width) * 4 / Double(encoded.width / 8))
        var whiteBorder = true
        for y in (top.y + 1)..<bottom.y {
            for x in (top.x + 1)..<(top.x + width - 1) where x < top.x + margin - 1 || x >= top.x + width - margin + 1 || y < top.y + margin - 1 || y >= bottom.y - margin + 2 {
                let offset = (y * image.width + x) * 4
                whiteBorder = whiteBorder && pixels[offset..<offset + 4].allSatisfy { $0 == 255 }
            }
        }
        XCTAssertTrue(whiteBorder, "The rendered QR must retain its four-module white border", file: file, line: line)

        // Compare all address ink with an unconstrained caption: a two-line truncation or
        // scaled-down address would lose ink even when the QR still contains the full payload.
        let reference = ImageRenderer(content: Text(verbatim: address.map(String.init).joined(separator: "\u{200B}"))
            .font(.caption2)
            .foregroundStyle(.secondary)
            .multilineTextAlignment(.center)
            .frame(width: CGFloat(image.width) / 3 - 24)
            .fixedSize(horizontal: false, vertical: true)
            .background(background(scheme))
            .environment(\.dynamicTypeSize, type)
            .environment(\.colorScheme, scheme))
        reference.scale = 3
        let caption = try XCTUnwrap(reference.cgImage)
        let captionPixels = try rgba(caption)
        let backgroundRed = Int(pixels[0])
        func ink(_ bytes: [UInt8], count: Int) -> Double {
            stride(from: 0, to: count, by: 4).reduce(0) { $0 + Double(abs(Int(bytes[$1]) - backgroundRed)) }
        }
        let expectedInk = ink(captionPixels, count: captionPixels.count)
        XCTAssertEqual(ink(pixels, count: top.y * image.width * 4), expectedInk, accuracy: expectedInk * 0.02, "The complete address must remain visible above the QR", file: file, line: line)
    }

    private func codes(in image: CGImage) throws -> [CIQRCodeFeature] {
        let detector = try XCTUnwrap(CIDetector(ofType: CIDetectorTypeQRCode, context: CIContext(), options: [CIDetectorAccuracy: CIDetectorAccuracyHigh]))
        return detector.features(in: CIImage(cgImage: image)).compactMap { $0 as? CIQRCodeFeature }
    }

    private func text(in image: CGImage) throws -> String {
        let request = VNRecognizeTextRequest()
        request.recognitionLevel = .accurate
        request.recognitionLanguages = ["en-US"]
        try VNImageRequestHandler(cgImage: image).perform([request])
        return (request.results ?? []).compactMap { $0.topCandidates(1).first?.string }.joined(separator: " ")
    }

    private func rgba(_ image: CGImage) throws -> [UInt8] {
        var pixels = [UInt8](repeating: 0, count: image.width * image.height * 4)
        let context = try XCTUnwrap(CGContext(data: &pixels, width: image.width, height: image.height, bitsPerComponent: 8, bytesPerRow: image.width * 4, space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue))
        context.draw(image, in: CGRect(x: 0, y: 0, width: image.width, height: image.height))
        return pixels
    }
}
