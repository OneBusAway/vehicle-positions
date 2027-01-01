import SwiftUI
import Testing
@testable import VehicleTracker

/// The status card's label line and the problem line are one string each,
/// styled by run, where they were texts added together. The words and the
/// one styled run must be as they were.
@Suite struct StyledLineTests {
    @Test func theCardsLabelLineSetsOnlyTheStopInSemibold() {
        let card = TripStatus.Card(tone: .onTime, symbol: "clock", answer: "On time",
                                   label: "Next stop", emphasis: "3rd Ave", line2: "7:18 AM · 232 m")
        let line = StatusCard.labelLine(card)

        #expect(String(line.characters) == "Next stop " + "3rd Ave".bidiIsolated)
        let fonts = line.runs.map { ($0.font, String(line[$0.range].characters)) }
        #expect(fonts.count == 2)
        #expect(fonts.first?.0 == nil)
        #expect(fonts.last?.0 == Font.title3.weight(.semibold))
        #expect(fonts.last?.1 == "3rd Ave".bidiIsolated)
    }

    @Test func aCardWithNoLabelNamesOnlyTheStop() {
        let card = TripStatus.Card(tone: .onTime, symbol: "clock", answer: "On time",
                                   label: "", emphasis: "3rd Ave", line2: "7:18 AM · 232 m")
        let line = StatusCard.labelLine(card)

        #expect(String(line.characters) == "3rd Ave".bidiIsolated)
        let fonts = line.runs.map { ($0.font, String(line[$0.range].characters)) }
        #expect(fonts.count == 1)
        #expect(fonts.first?.0 == Font.title3.weight(.semibold))
    }

    @Test func theProblemLineSetsOnlyWhatHappenedInTheHeadline() {
        let problem = TripStatus.Problem(kind: .noNetwork, symbol: "wifi.slash", what: "No connection",
                                         meaning: "Riders can't see you")
        let line = ProblemLine.words(problem)

        #expect(String(line.characters) == "No connection · Riders can't see you")
        let fonts = line.runs.map { ($0.font, String(line[$0.range].characters)) }
        #expect(fonts.count == 2)
        #expect(fonts.first?.0 == Font.headline)
        #expect(fonts.first?.1 == "No connection")
        #expect(fonts.last?.0 == nil)
    }
}
