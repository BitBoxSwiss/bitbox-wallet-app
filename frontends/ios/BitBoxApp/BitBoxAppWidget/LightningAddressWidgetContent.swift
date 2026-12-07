import SwiftUI
import WidgetKit

struct LightningAddressWidgetContent: View {
    let address: String?
    private final class Resources {}
    private static let bundle = Bundle(for: Resources.self)

    var body: some View {
        GeometryReader { geometry in
            ViewThatFits(in: .vertical) {
                if let address, let qrCode = LightningAddressQRCode.image(for: address) {
                    receivingAddress(address, qrCode: qrCode, showLogo: true)
                        .frame(width: geometry.size.width)
                    receivingAddress(address, qrCode: qrCode, showLogo: false)
                        .frame(width: geometry.size.width)
                    message("lightningWidget.openApp")
                        .fixedSize(horizontal: false, vertical: true)
                    openApp
                } else {
                    VStack(spacing: 8) {
                        Image(systemName: "qrcode")
                            .font(.largeTitle)
                            .foregroundStyle(.secondary)
                            .accessibilityHidden(true)
                        message("lightningWidget.empty")
                            .fixedSize(horizontal: false, vertical: true)
                        logo
                    }
                    message("lightningWidget.empty")
                        .fixedSize(horizontal: false, vertical: true)
                    openApp
                }
            }
            .frame(width: geometry.size.width, height: geometry.size.height)
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
    }

    private func receivingAddress(_ address: String, qrCode: CGImage, showLogo: Bool) -> some View {
        VStack(spacing: 6) {
            // Break between characters without adding hyphens to a receiving address.
            Text(verbatim: address.map(String.init).joined(separator: "\u{200B}"))
                .font(.caption2)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityLabel(Text("lightningWidget.address", bundle: Self.bundle))
                .accessibilityValue(address)

            // The ideal height lets ViewThatFits reserve a usable QR before adding branding.
            qrImage(qrCode)
                .scaledToFit()
                .frame(minWidth: 80, minHeight: 80, idealHeight: 80)
                .accessibilityHidden(true)

            if showLogo {
                logo
            }
        }
    }

    private var openApp: some View {
        message("lightningWidget.open")
            .lineLimit(2)
            .minimumScaleFactor(0.5)
    }

    private var logo: some View {
        Image("dbb_logo_light", bundle: Self.bundle)
            .resizable()
            .scaledToFit()
            .frame(height: 18)
            .accessibilityHidden(true)
    }

    private func message(_ key: LocalizedStringKey) -> some View {
        Text(key, bundle: Self.bundle)
            .font(.caption)
            .multilineTextAlignment(.center)
    }

    @ViewBuilder
    private func qrImage(_ image: CGImage) -> some View {
        if #available(iOS 18.0, *) {
            Image(decorative: image, scale: 1)
                .resizable()
                .interpolation(.none)
                .widgetAccentedRenderingMode(.fullColor)
        } else {
            Image(decorative: image, scale: 1)
                .resizable()
                .interpolation(.none)
        }
    }
}
