import CoreImage.CIFilterBuiltins

enum LightningAddressQRCode {
    private static let context = CIContext()

    static func image(for address: String) -> CGImage? {
        guard !address.isEmpty else { return nil }
        let filter = CIFilter.qrCodeGenerator()
        // Match the receive screen: encode the Lightning address itself.
        filter.message = Data(address.utf8)
        filter.correctionLevel = "M"
        guard let code = filter.outputImage else { return nil }

        // QR codes need four white modules on every side, including in dark and tinted widgets.
        // Core Image includes one module; add the remaining three.
        let bounds = code.extent.insetBy(dx: -3, dy: -3)
        let background = CIImage(color: .white).cropped(to: bounds)
        let image = code.composited(over: background)
            .transformed(by: CGAffineTransform(scaleX: 8, y: 8))
        return context.createCGImage(image, from: image.extent)
    }
}
