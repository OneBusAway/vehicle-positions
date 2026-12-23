import SwiftUI

/// Asks whether to end the trip once it has come to its last stop, under the
/// status card and any problem line. Its buttons share a line, or in large
/// text take one each.
struct LastStopCard: View {
    let onKeepGoing: () -> Void
    let onEndTrip: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(TripStatusText.lastStopTitle)
                .font(.headline)
                .accessibilityAddTraits(.isHeader)
            ViewThatFits(in: .horizontal) {
                HStack(spacing: 12) { buttons }
                VStack(spacing: 12) { buttons }
            }
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(.secondarySystemGroupedBackground), in: RoundedRectangle(cornerRadius: 24, style: .continuous))
        .shadow(color: .black.opacity(0.18), radius: 12, y: 4)
        // Larger than this and the card would cover the map (DESIGN-iOS §2.2).
        .dynamicTypeSize(...DynamicTypeSize.accessibility2)
    }

    @ViewBuilder private var buttons: some View {
        Button(action: onKeepGoing) { label(TripStatusText.keepGoing) }
            .buttonStyle(.glass)
        Button(action: onEndTrip) { label(TripStatusText.endTrip).foregroundStyle(.onAccent) }
            .buttonStyle(.glassProminent)
    }

    private func label(_ words: String) -> some View {
        Text(words)
            .font(.headline)
            .lineLimit(1)
            .padding(.horizontal, 6)
            .frame(maxWidth: .infinity, minHeight: 40)
    }
}
