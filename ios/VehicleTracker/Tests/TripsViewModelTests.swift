import Foundation
import Testing
@testable import VehicleTracker

@Suite struct TripRunTests {
    func trip(_ id: String, _ start: Date, _ end: Date) -> TripSummary {
        TripSummary(id: id, headsign: "H", directionID: nil, startsAt: start, endsAt: end, firstStop: "A", lastStop: "B")
    }

    @Test func picksTheRunContainingNow() {
        let trips = [trip("a", TripFixtures.at(7, 0), TripFixtures.at(7, 30)), trip("b", TripFixtures.at(8, 0), TripFixtures.at(8, 30)), trip("c", TripFixtures.at(9, 0), TripFixtures.at(9, 30))]
        #expect(TripRun.highlighted(in: trips, now: TripFixtures.at(8, 10))?.id == "b")
    }

    @Test func otherwisePicksTheNextToStart() {
        let trips = [trip("a", TripFixtures.at(7, 0), TripFixtures.at(7, 30)), trip("c", TripFixtures.at(9, 0), TripFixtures.at(9, 30))]
        #expect(TripRun.highlighted(in: trips, now: TripFixtures.at(8, 10))?.id == "c")
    }

    @Test func nilWhenEveryRunIsOver() {
        let trips = [trip("a", TripFixtures.at(7, 0), TripFixtures.at(7, 30))]
        #expect(TripRun.highlighted(in: trips, now: TripFixtures.at(8, 10)) == nil)
        #expect(TripRun.highlighted(in: [], now: TripFixtures.at(8, 10)) == nil)
    }

    @Test func onAFrequentRoutePicksTheRunStartingNearestNow() {
        // Six runs are under way at 14:03; the earliest of them, 13:10, is
        // nearly over. The driver is about to drive the 14:00.
        #expect(TripRun.highlighted(in: TripFixtures.frequentService, now: TripFixtures.at(14, 3))?.id == "14:00")
        #expect(TripRun.highlighted(in: TripFixtures.frequentService, now: TripFixtures.at(14, 7))?.id == "14:10")
    }

    @Test func aTieGoesToTheLaterStart() {
        let trips = [trip("a", TripFixtures.at(8, 0), TripFixtures.at(8, 30)), trip("b", TripFixtures.at(9, 0), TripFixtures.at(9, 30))]
        #expect(TripRun.highlighted(in: trips, now: TripFixtures.at(8, 30))?.id == "b")
        #expect(TripRun.highlighted(in: trips, now: TripFixtures.at(8, 29))?.id == "a")
    }

    @Test func skipsARunThatHasEndedEvenWithTheNearestStart() {
        let trips = [trip("a", TripFixtures.at(8, 0), TripFixtures.at(8, 5)), trip("b", TripFixtures.at(8, 20), TripFixtures.at(8, 40))]
        #expect(TripRun.highlighted(in: trips, now: TripFixtures.at(8, 7))?.id == "b")
    }

    @Test func aRunEndingExactlyNowStillCounts() {
        let trips = [trip("a", TripFixtures.at(8, 0), TripFixtures.at(8, 30))]
        #expect(TripRun.highlighted(in: trips, now: TripFixtures.at(8, 30))?.id == "a")
        #expect(TripRun.highlighted(in: trips, now: TripFixtures.at(8, 30, 1)) == nil)
    }

    @Test func onASparseRouteKeepsTheRunUnderWay() {
        let trips = [trip("a", TripFixtures.at(6, 0), TripFixtures.at(10, 0)), trip("b", TripFixtures.at(14, 0), TripFixtures.at(15, 0))]
        #expect(TripRun.highlighted(in: trips, now: TripFixtures.at(9, 0))?.id == "a")
    }

    @Test func opensAtTheRunJustBeforeTheHighlightedOne() {
        let trips = [trip("a", TripFixtures.at(7, 0), TripFixtures.at(7, 30)), trip("b", TripFixtures.at(8, 0), TripFixtures.at(8, 30)), trip("c", TripFixtures.at(9, 0), TripFixtures.at(9, 30))]
        #expect(TripRun.openAt(in: trips, now: TripFixtures.at(8, 10)) == "a")
        #expect(TripRun.openAt(in: TripFixtures.frequentService, now: TripFixtures.at(14, 3)) == "13:50")
    }

    /// The run the driver has just ended at 8:30, on block "7", from A to B.
    var finished: TripSummary {
        var run = trip("done", TripFixtures.at(8, 0), TripFixtures.at(8, 30))
        run.blockID = "7"
        return run
    }

    /// One of the route's runs back, from where `finished` ended.
    func back(_ id: String, _ start: Date, block: String = "") -> TripSummary {
        TripSummary(id: id, headsign: "H", directionID: 1, startsAt: start, endsAt: start.addingTimeInterval(1800),
                    firstStop: "B", lastStop: "A", blockID: block)
    }

    func afterFinished(_ trips: TripSummary..., now: Date = TripFixtures.at(8, 30), after run: TripSummary? = nil) -> String? {
        TripRun.highlighted(in: [run ?? finished] + trips, now: now, after: run ?? finished)?.id
    }

    @Test func afterAFinishedRunPicksTheNextOnItsBlock() {
        #expect(afterFinished(back("first", TripFixtures.at(8, 31)), back("mine", TripFixtures.at(8, 45), block: "7"),
                              back("later", TripFixtures.at(9, 45), block: "7")) == "mine", "not the one leaving first, nor the block's last")
        var elsewhere = trip("elsewhere", TripFixtures.at(8, 50), TripFixtures.at(9, 20))
        elsewhere.blockID = "7"
        #expect(afterFinished(back("near", TripFixtures.at(8, 31)), elsewhere) == "elsewhere", "from another stop than the one it ended at")
        #expect(afterFinished(back("missed", TripFixtures.at(8, 35), block: "7"), back("mine", TripFixtures.at(9, 40), block: "7"),
                              back("near", TripFixtures.at(9, 10)), now: TripFixtures.at(9, 6)) == "mine", "not one that is over by now")
    }

    @Test func withoutANextOnItsBlockPicksTheNearestRunFromWhereItEnded() {
        let same = trip("same way", TripFixtures.at(8, 32), TripFixtures.at(9, 2))
        var noBlock = finished
        noBlock.blockID = ""
        #expect(afterFinished(same, back("back", TripFixtures.at(8, 40)), after: noBlock) == "back", "no blocks in the feed")
        #expect(afterFinished(same, back("back", TripFixtures.at(8, 40), block: "9")) == "back", "the block's last run")
        var before = back("before", TripFixtures.at(7, 50), block: "7")
        before.endsAt = TripFixtures.at(9, 0)
        #expect(afterFinished(before, same, back("back", TripFixtures.at(8, 40))) == "back", "a run of the block from before it is not its next")
    }

    @Test func followsItsBlockNoFurtherThanARunFrequenciesTxtRuns() {
        var frequent = back("frequent", TripFixtures.at(8, 40), block: "7")
        frequent.fromFrequencies = true
        let noon = back("noon", TripFixtures.at(12, 0), block: "7")
        #expect(afterFinished(back("near", TripFixtures.at(8, 35)), frequent, noon) == "near")
        #expect(afterFinished(back("near", TripFixtures.at(9, 15)), frequent, noon, now: TripFixtures.at(9, 11)) == "near", "its pattern being over says nothing")
        #expect(afterFinished(back("near", TripFixtures.at(8, 35)), back("mine", TripFixtures.at(8, 39), block: "7"), frequent, noon) == "mine",
                "one before it is still the next")
    }

    @Test func withoutANextOnItsBlockNeverPicksARunThatLeftBeforeTheFinishedOneWasDueIn() {
        let left = back("left", TripFixtures.at(8, 20))
        #expect(afterFinished(left, back("back", TripFixtures.at(8, 45))) == "back", "nearer now, but the driver was still on the way")
        #expect(afterFinished(left, back("back", TripFixtures.at(8, 30))) == "back", "the minute it was due in is soon enough")
        #expect(afterFinished(left, back("back", TripFixtures.at(8, 45)), now: TripFixtures.at(8, 21)) == "back", "ended early")
        let near = trip("near", TripFixtures.at(8, 25), TripFixtures.at(8, 55))
        #expect(afterFinished(near, trip("same way", TripFixtures.at(8, 50), TripFixtures.at(9, 20))) == "same way", "nor one from another stop")
        #expect(afterFinished(left, near) == nil, "none is better than one already gone")
    }

    @Test func afterARunFrequenciesTxtRunsGoesByTheStopItEndedAtAlone() {
        // Its pattern is from 6:00 to 6:30, whenever it ran.
        var pattern = finished
        pattern.startsAt = TripFixtures.at(6, 0)
        pattern.endsAt = TripFixtures.at(6, 30)
        pattern.fromFrequencies = true
        var onItsBlock = trip("block", TripFixtures.at(8, 31), TripFixtures.at(9, 1))
        onItsBlock.blockID = "7"
        #expect(afterFinished(onItsBlock, back("back", TripFixtures.at(8, 45)), after: pattern) == "back", "not its block's, which has no order to go by")
        // A pattern later than now says no more about when this run was due in.
        pattern.startsAt = TripFixtures.at(9, 0)
        pattern.endsAt = TripFixtures.at(9, 30)
        #expect(afterFinished(back("back", TripFixtures.at(8, 45)), after: pattern) == "back")
        #expect(afterFinished(trip("same way", TripFixtures.at(8, 50), TripFixtures.at(9, 20)), after: pattern) == "same way", "with none from there, the nearest")
    }

    @Test func withNoRunFromWhereItEndedPicksTheNearestOfTheRestButNotTheFinishedRun() {
        let next = trip("same way", TripFixtures.at(8, 50), TripFixtures.at(9, 20))
        #expect(TripRun.highlighted(in: [finished, next], now: TripFixtures.at(8, 20))?.id == "done", "ended early, it is still the nearest by the clock")
        #expect(afterFinished(next, now: TripFixtures.at(8, 20)) == "same way")
        var unnamed = finished
        unnamed.blockID = ""
        unnamed.lastStop = ""
        var far = back("far", TripFixtures.at(9, 30))
        far.firstStop = ""
        #expect(afterFinished(far, next, after: unnamed) == "same way", "two stops with no name are not the same stop")
    }

    @Test func afterTheDaysLastRunThereIsNoneToPick() {
        #expect(afterFinished(trip("over", TripFixtures.at(7, 0), TripFixtures.at(7, 30)), now: TripFixtures.at(8, 25)) == nil)
        var atOnce = finished
        atOnce.endsAt = atOnce.startsAt
        #expect(afterFinished(now: TripFixtures.at(8, 0), after: atOnce) == nil, "nor the finished run itself, due in the minute it left")
    }

    @Test func opensAtTheHighlightedRunWhenItIsTheFirst() {
        let trips = [trip("a", TripFixtures.at(7, 0), TripFixtures.at(7, 30)), trip("b", TripFixtures.at(8, 0), TripFixtures.at(8, 30))]
        #expect(TripRun.openAt(in: trips, now: TripFixtures.at(6, 0)) == "a")
    }

    @Test func opensAtTheLastRunOnceEveryRunIsOver() {
        let trips = [trip("a", TripFixtures.at(7, 0), TripFixtures.at(7, 30)), trip("b", TripFixtures.at(8, 0), TripFixtures.at(8, 30))]
        #expect(TripRun.openAt(in: trips, now: TripFixtures.at(9, 0)) == "b")
        #expect(TripRun.openAt(in: [], now: TripFixtures.at(9, 0)) == nil)
    }
}
