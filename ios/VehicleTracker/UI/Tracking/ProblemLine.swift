import SwiftUI

/// One ink line under the status card while reports are not getting through:
/// what happened, then what it means (DESIGN-iOS §4.7.2). Location stopped
/// carries a Resume button; the two Settings problems make the whole line a
/// button that opens the app's page in Settings.
struct ProblemLine: View {
    let problem: TripStatus.Problem
    let onResume: () -> Void

    @Environment(\.openURL) private var openURL

    var body: some View {
        switch problem.action {
        case .openSettings:
            Button { openURL(.appSettings) } label: { line }
                .buttonStyle(.plain)
                .accessibilityLabel(spoken)
                .accessibilityHint(TripStatusText.opensSettings)
        case .resume:
            // One element: a double tap resumes, as the button beside the
            // words does.
            line
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(spoken)
                .accessibilityAddTraits(.isButton)
                .accessibilityAction { onResume() }
        case nil:
            line
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(spoken)
        }
    }

    private var spoken: String {
        TripStatusText.spokenProblem(what: problem.what, meaning: problem.meaning)
    }

    private var line: some View {
        HStack(spacing: 12) {
            Image(systemName: problem.symbol)
                .font(.system(size: 22))
                .symbolRenderingMode(.hierarchical)
                .foregroundStyle(.amber)
            Text(Self.words(problem))
                .font(.body)
                .foregroundStyle(.problemContent)
                .frame(maxWidth: .infinity, alignment: .leading)
            if problem.action == .resume {
                Button(TripStatusText.resume, action: onResume)
                    .buttonStyle(.glass)
                    .controlSize(.small)
            }
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 8)
        .frame(minHeight: 52)
        .background(.problemContainer, in: RoundedRectangle(cornerRadius: 18, style: .continuous))
        .shadow(color: .black.opacity(0.18), radius: 12, y: 4)
    }

    /// What happened in the headline weight, then what it means, wrapping as
    /// one run of text. Built as one string rather than by adding texts,
    /// which iOS 26 deprecates, and joined as `TripStatusText.pair` joins
    /// CarPlay's Reports row, so each language uses its own separator.
    static func words(_ problem: TripStatus.Problem) -> AttributedString {
        var what = AttributedString(problem.what)
        what.font = .headline
        return AttributedString(localized: "\(what) · \(problem.meaning)", comment: "The problem line under the status card: what happened, in a heavier weight, then what it means, e.g. 'No connection · Riders can't see you'.")
    }
}
