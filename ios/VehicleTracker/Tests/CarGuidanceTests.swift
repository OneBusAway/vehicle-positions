import Foundation
import Testing
@testable import VehicleTracker

/// When the car starts turn-by-turn guidance for a trip.
@Suite struct CarGuidanceTests {
    let active = ActiveTrip(serverTripID: 7, vehicle: Vehicle(id: "4317", label: "Bus 4317"), trip: TripFixtures.t1,
                            startedAt: TripFixtures.at(8, 0), driverEmail: "d@test.com")

    @Test func aRunningTripStartsGuidanceOnce() {
        #expect(CarGuidance.starts(phase: .active(active), navigatingTripID: nil, suspendedTripID: nil))
        #expect(!CarGuidance.starts(phase: .active(active), navigatingTripID: active.trip.id, suspendedTripID: nil))
    }

    @Test func aDifferentRunStartsItAfresh() {
        #expect(CarGuidance.starts(phase: .active(active), navigatingTripID: "the run before", suspendedTripID: nil))
    }

    /// The car's own navigation took over: the driver gets guidance back
    /// with the Guidance button, not by itself.
    @Test func aTripWhoseGuidanceWasGivenUpDoesNotStartIt() {
        #expect(!CarGuidance.starts(phase: .active(active), navigatingTripID: nil, suspendedTripID: active.trip.id))
    }

    /// End on the car, from a running trip or from a paused one: guidance
    /// started for the length of the request would put up the first stop,
    /// and could take over another app's guidance, only to finish again.
    @Test func aTripBeingEndedStartsNone() {
        #expect(!CarGuidance.starts(phase: .ending(active), navigatingTripID: nil, suspendedTripID: nil))
    }

    @Test func noTripOrAPausedOneStartsNone() {
        for phase: TripSession.Phase in [.signedOut, .idle, .starting, .paused(active)] {
            #expect(!CarGuidance.starts(phase: phase, navigatingTripID: nil, suspendedTripID: nil), "\(phase)")
        }
    }

    @Test func pickerStacksPopOnlyOnceNoLongerIdleOrStarting() {
        for phase: TripSession.Phase in [.signedOut, .paused(active), .active(active), .ending(active)] {
            #expect(CarGuidance.popsPickers(phase: phase), "\(phase)")
        }
        for phase: TripSession.Phase in [.idle, .starting] {
            #expect(!CarGuidance.popsPickers(phase: phase), "\(phase)")
        }
    }

    @Test func otherAlertsAreDismissedOnlyWhenSignedOut() {
        #expect(CarGuidance.dismissesModal(for: .signedOut, askedTripID: nil))
        for phase: TripSession.Phase in [.idle, .starting, .paused(active), .active(active), .ending(active)] {
            #expect(!CarGuidance.dismissesModal(for: phase, askedTripID: nil), "\(phase)")
        }
    }

    @Test func anEndQuestionStaysWhileItsTripIsTheActiveOne() {
        for phase: TripSession.Phase in [.paused(active), .active(active), .ending(active)] {
            #expect(!CarGuidance.dismissesModal(for: phase, askedTripID: 7), "\(phase)")
        }
    }

    @Test func anEndQuestionGoesOnceItsTripIsOver() {
        for phase: TripSession.Phase in [.signedOut, .idle, .starting] {
            #expect(CarGuidance.dismissesModal(for: phase, askedTripID: 7), "\(phase)")
        }
    }

    /// The same run started again has a new number from the server.
    @Test func anEndQuestionGoesWhenAnotherTripIsActive() {
        var next = active
        next.serverTripID = 8
        for phase: TripSession.Phase in [.paused(next), .active(next), .ending(next)] {
            #expect(CarGuidance.dismissesModal(for: phase, askedTripID: 7), "\(phase)")
        }
    }

    @Test func loadErrorsReturnToRootOnUnauthorizedOrNotSignedIn() {
        #expect(CarGuidance.returnsToRoot(unauthorizedHandled: true, error: APIError.transport("x")))
        #expect(CarGuidance.returnsToRoot(unauthorizedHandled: false, error: TripSessionError.notSignedIn))
        #expect(!CarGuidance.returnsToRoot(unauthorizedHandled: false, error: APIError.transport("offline")))
    }
}
