import SwiftUI

/// The schedule answer at the top of the map: a symbol in a disc, the answer,
/// and the next stop with its time and distance (DESIGN-iOS §4.7.1), or how
/// many reports wait on the phone in place of the time and distance.
struct StatusCard: View {
    let status: TripStatus

    @ScaledMetric(relativeTo: .largeTitle) private var answerSize = 40.0

    var body: some View {
        let card = status.card
        HStack(alignment: .top, spacing: 14) {
            ZStack {
                Circle().fill(.white.opacity(0.18))
                Image(systemName: card.symbol)
                    .font(.system(size: 24, weight: .semibold))
                    .symbolRenderingMode(.hierarchical)
                    .contentTransition(.symbolEffect(.replace))
            }
            .frame(width: 48, height: 48)
            VStack(alignment: .leading, spacing: 4) {
                Text(card.answer)
                    .font(.system(size: answerSize, weight: .semibold))
                    .monospacedDigit()
                    .lineLimit(1)
                    .minimumScaleFactor(0.6)
                    .contentTransition(.numericText())
                    .animation(.smooth(duration: 0.25), value: card.answer)
                Text(Self.labelLine(card))
                    .font(Self.labelFont)
                    .lineLimit(2)
                Text(card.line2)
                    .font(.body)
                    .monospacedDigit()
                    .lineLimit(2)
            }
        }
        .foregroundStyle(.onStatusFill)
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(card.tone.fill, in: RoundedRectangle(cornerRadius: 24, style: .continuous))
        .shadow(color: .black.opacity(0.18), radius: 12, y: 4)
        // The fill and the symbol cross-fade when the kind of answer changes,
        // never on the fixes in between (DESIGN-iOS §2.6).
        .animation(.smooth(duration: 0.25), value: status.category)
        // Larger than this and the card would cover the map (DESIGN-iOS §2.2).
        .dynamicTypeSize(...DynamicTypeSize.accessibility2)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(status.sentence)
        // Read after the sentence, which keeps the next stop's time and
        // distance that the line took the place of.
        .accessibilityValue(status.reportsWaiting ?? "")
        .accessibilityAddTraits(.updatesFrequently)
    }

    private static let labelFont = Font.title3

    /// The label, then the stop or vehicle it names in semibold, as one
    /// string: iOS 26 deprecates adding texts, and interpolating them would
    /// make a new string to translate.
    static func labelLine(_ card: TripStatus.Card) -> AttributedString {
        var emphasis = AttributedString(card.emphasis.bidiIsolated)
        emphasis.font = labelFont.weight(.semibold)
        guard !card.label.isEmpty else { return emphasis }
        return AttributedString(card.label + " ") + emphasis
    }
}
