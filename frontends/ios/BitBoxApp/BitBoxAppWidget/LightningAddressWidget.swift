import SwiftUI
import WidgetKit

struct LightningAddressEntry: TimelineEntry {
    let date: Date
    let address: String?
}

struct LightningAddressProvider: TimelineProvider {
    func placeholder(in context: Context) -> LightningAddressEntry {
        LightningAddressEntry(date: Date(), address: nil)
    }

    func getSnapshot(in context: Context, completion: @escaping (LightningAddressEntry) -> Void) {
        completion(entry())
    }

    func getTimeline(in context: Context, completion: @escaping (Timeline<LightningAddressEntry>) -> Void) {
        completion(Timeline(entries: [entry()], policy: .never))
    }

    private func entry() -> LightningAddressEntry {
        LightningAddressEntry(
            date: Date(),
            address: LightningWidgetStore().read().address
        )
    }
}

struct LightningAddressWidget: Widget {
    var body: some WidgetConfiguration {
        StaticConfiguration(kind: WidgetShared.lightningWidgetKind, provider: LightningAddressProvider()) { entry in
            LightningAddressWidgetView(entry: entry)
        }
        .configurationDisplayName("lightningWidget.name")
        .description("lightningWidget.description")
        .supportedFamilies([.systemSmall, .systemLarge])
        .contentMarginsDisabled()
    }
}

struct LightningAddressWidgetView: View {
    let entry: LightningAddressEntry
    @Environment(\.colorScheme) private var colorScheme

    var body: some View {
        LightningAddressWidgetContent(address: entry.address)
            .containerBackground(colorScheme == .dark ? Color(hex: 0x1c1c1c) : Color(hex: 0xf2f2f7), for: .widget)
    }
}
