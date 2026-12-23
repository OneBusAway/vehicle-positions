import Foundation
import Observation

/// How full the vehicle is, as the driver says it: the four GTFS-RT
/// `OccupancyStatus` values the Tracking screen offers, spelled as
/// `POST /api/v1/locations` takes them.
nonisolated enum Occupancy: String, Sendable, Codable, CaseIterable {
    case manySeatsAvailable = "MANY_SEATS_AVAILABLE"
    case fewSeatsAvailable = "FEW_SEATS_AVAILABLE"
    case standingRoomOnly = "STANDING_ROOM_ONLY"
    case full = "FULL"

    /// One step fuller (`up`) or emptier than `current`, where nil is "not
    /// set" and sits below the emptiest; it stops at either end. VoiceOver's
    /// swipe up and down on the row.
    static func stepped(_ current: Occupancy?, up: Bool) -> Occupancy? {
        let all: [Occupancy?] = [nil] + allCases
        let index = all.firstIndex(of: current) ?? 0
        return all[up ? min(index + 1, all.count - 1) : max(index - 1, 0)]
    }
}

/// The driver's occupancy choice, which belongs to one trip and one driver:
/// it is kept with the trip's GTFS id and service date and the server's number
/// for it, so a new trip starts with none, and so does the next run of a
/// frequencies.txt trip, whose id is the same all day. It is kept with the
/// driver and server signed in too, so the next driver on a shared phone, or
/// the same driver on another server, starts that trip with none as well.
/// Kept in `UserDefaults`, so a relaunch keeps it. Only the latest choice is
/// kept.
@MainActor @Observable
final class OccupancyChoice {
    /// The one the trip sheet and the reporter share, going by the app's
    /// sign-in and its trip.
    static let shared = OccupancyChoice(session: AppContainer.shared.session)
    nonisolated static let key = "occupancy-choice"

    /// One saved by a build before the hashed owner key was kept (including
    /// unowned or plaintext-email records) does not decode and no one takes it up.
    private nonisolated struct Stored: Codable, Equatable {
        var ownerKey: String
        var tripID: String
        var serviceDate: String
        /// Nil in one saved before it was kept, which no trip takes up.
        var serverTripID: Int64?
        var occupancy: Occupancy
    }

    private let defaults: UserDefaults
    /// Who is signed in, and to which server, and the trip in hand.
    let session: TripSession
    private var stored: Stored?

    init(defaults: UserDefaults = .standard, session: TripSession) {
        self.defaults = defaults
        self.session = session
        if let data = defaults.data(forKey: Self.key) {
            if let decoded = try? JSONCoding.decoder.decode(Stored.self, from: data) {
                stored = decoded
            } else {
                // Remove any legacy payload so plaintext email written by an
                // earlier build does not linger in UserDefaults.
                defaults.removeObject(forKey: Self.key)
            }
        }
    }

    private var currentOwnerKey: String? {
        OfflineFixQueue.Owner(server: session.settings.serverURLString, email: session.settings.email)?.key
    }

    /// The choice for this trip, if the driver and server signed in made it,
    /// told apart as `TripSession` tells a stored trip's: email case, a
    /// trailing slash or a written-out port don't make another.
    func occupancy(tripID: String, serviceDate: String) -> Occupancy? {
        guard let stored, stored.tripID == tripID, stored.serviceDate == serviceDate,
              stored.serverTripID == session.activeTrip?.serverTripID,
              let ownerKey = currentOwnerKey, stored.ownerKey == ownerKey else { return nil }
        return stored.occupancy
    }

    /// A tap on `occupancy`: it becomes the choice, or clears it when it
    /// already was.
    func choose(_ occupancy: Occupancy, tripID: String, serviceDate: String) {
        let current = self.occupancy(tripID: tripID, serviceDate: serviceDate)
        set(current == occupancy ? nil : occupancy, tripID: tripID, serviceDate: serviceDate)
    }

    func set(_ occupancy: Occupancy?, tripID: String, serviceDate: String) {
        stored = occupancy.flatMap { value in
            currentOwnerKey.map {
                Stored(ownerKey: $0, tripID: tripID, serviceDate: serviceDate,
                       serverTripID: session.activeTrip?.serverTripID, occupancy: value)
            }
        }
        if let stored, let data = try? JSONCoding.encoder.encode(stored) {
            defaults.set(data, forKey: Self.key)
        } else {
            defaults.removeObject(forKey: Self.key)
        }
    }
}
