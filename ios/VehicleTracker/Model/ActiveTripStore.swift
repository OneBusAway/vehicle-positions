import Foundation
import OSLog

/// What a trip has come to by its last stop, kept beside the stored trip so
/// that it holds when iOS closes the app mid-trip. A trip only ever gains
/// them.
nonisolated struct TripMarks: OptionSet, Codable, Sendable {
    let rawValue: Int

    /// The vehicle has been on a part of the route that is nowhere near its
    /// end.
    static let driven = TripMarks(rawValue: 1 << 0)
    /// The trip has come to its last stop, wherever the vehicle goes from
    /// there.
    static let reachedLastStop = TripMarks(rawValue: 1 << 1)
    /// The driver chose to keep going there, so Tracking doesn't ask about
    /// ending this trip again.
    static let keepGoing = TripMarks(rawValue: 1 << 2)
}

/// Where the active trip survives a relaunch (spec §5.6), along with its
/// marks, how many of its reports the server accepted, and the ends of trips
/// that were ended on this phone only and have not reached the server.
nonisolated protocol ActiveTripStoring: Sendable {
    func load() throws -> ActiveTrip?
    func save(_ trip: ActiveTrip) throws
    /// Removes the trip, its marks and its sent count.
    func clear() throws
    /// The marks of trip `serverTripID`; none when none were kept for it.
    func loadMarks(for serverTripID: Int64) -> TripMarks
    func saveMarks(_ marks: TripMarks, for serverTripID: Int64) throws
    /// The reports the server accepted on trip `serverTripID`; 0 when none
    /// were kept for it.
    func loadSent(for serverTripID: Int64) -> Int
    func saveSent(_ count: Int, for serverTripID: Int64) throws
    /// Whether trip `serverTripID` was reporting when the app last ran: set
    /// when tracking begins, and cleared by the launch that takes the trip up
    /// paused. Only a trip that was reporting is carried on by a background
    /// relaunch; one the driver left at Resume your trip? is not. False when
    /// none was kept for it.
    func loadReporting(for serverTripID: Int64) -> Bool
    func saveReporting(_ reporting: Bool, for serverTripID: Int64) throws
    func loadPendingEnds() throws -> [PendingTripEnd]
    /// An empty list removes them all.
    func savePendingEnds(_ ends: [PendingTripEnd]) throws
}

/// `active-trip.json` in the app's Application Support directory, and
/// `active-trip-sent.json`, `active-trip-reporting.json` and
/// `pending-trip-ends.json` beside it. The sent count and the reporting flag
/// have files of their own: the count changes every few seconds, and the
/// trip's file carries the whole route, too much to write again for one
/// number.
nonisolated final class FileActiveTripStore: ActiveTripStoring, Sendable {
    private let url: URL
    /// `active-trip-marks.json`, a file of its own as the sent count's is.
    private let marksURL: URL
    private let sentURL: URL
    private let reportingURL: URL
    private let pendingEndsURL: URL
    private let log = Logger(subsystem: "org.onebusaway.vehicletracker", category: "active-trip-store")

    init(directory: URL? = nil) {
        let base = directory ?? FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
        url = base.appending(path: "active-trip.json")
        marksURL = base.appending(path: "active-trip-marks.json")
        sentURL = base.appending(path: "active-trip-sent.json")
        reportingURL = base.appending(path: "active-trip-reporting.json")
        pendingEndsURL = base.appending(path: "pending-trip-ends.json")
    }

    /// `URL.path()` keeps percent-encoding by default, and the Application
    /// Support directory has a space in its name — so the encoded path never
    /// names a file that exists. Every path check here goes through these.
    private var filePath: String { url.path(percentEncoded: false) }
    private var marksPath: String { marksURL.path(percentEncoded: false) }
    private var sentPath: String { sentURL.path(percentEncoded: false) }
    private var reportingPath: String { reportingURL.path(percentEncoded: false) }
    private var pendingEndsPath: String { pendingEndsURL.path(percentEncoded: false) }

    func load() throws -> ActiveTrip? {
        guard FileManager.default.fileExists(atPath: filePath) else { return nil }
        do {
            return try JSONCoding.decoder.decode(ActiveTrip.self, from: Data(contentsOf: url))
        } catch {
            // Written by an incompatible build; a trip we cannot read is one we
            // cannot resume, or end from this phone.
            try? clear()
            return nil
        }
    }

    func save(_ trip: ActiveTrip) throws {
        try FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
        try JSONCoding.encoder.encode(trip).write(to: url, options: .atomic)
    }

    func clear() throws {
        if FileManager.default.fileExists(atPath: filePath) {
            try FileManager.default.removeItem(at: url)
        }
        if FileManager.default.fileExists(atPath: marksPath) {
            try FileManager.default.removeItem(at: marksURL)
        }
        if FileManager.default.fileExists(atPath: sentPath) {
            try FileManager.default.removeItem(at: sentURL)
        }
        if FileManager.default.fileExists(atPath: reportingPath) {
            try FileManager.default.removeItem(at: reportingURL)
        }
    }

    // A trip stored by a build before marks were kept has no file, and reads
    // none, as a fresh trip does.
    func loadMarks(for serverTripID: Int64) -> TripMarks {
        guard FileManager.default.fileExists(atPath: marksPath) else { return [] }
        do {
            let kept = try JSONCoding.decoder.decode(KeptMarks.self, from: Data(contentsOf: marksURL))
            return kept.serverTripID == serverTripID ? kept.marks : []
        } catch {
            log.error("could not read the trip's marks; it starts again with none: \(String(describing: error), privacy: .public)")
            return []
        }
    }

    func saveMarks(_ marks: TripMarks, for serverTripID: Int64) throws {
        try FileManager.default.createDirectory(at: marksURL.deletingLastPathComponent(), withIntermediateDirectories: true)
        try JSONCoding.encoder.encode(KeptMarks(serverTripID: serverTripID, marks: marks)).write(to: marksURL, options: .atomic)
    }

    // A trip stored by a build before counts were kept has no file, and
    // reads 0, as a fresh trip does.
    func loadSent(for serverTripID: Int64) -> Int {
        guard FileManager.default.fileExists(atPath: sentPath) else { return 0 }
        do {
            let sent = try JSONCoding.decoder.decode(SentCount.self, from: Data(contentsOf: sentURL))
            return sent.serverTripID == serverTripID ? sent.count : 0
        } catch {
            log.error("could not read the sent count; it starts again from 0: \(String(describing: error), privacy: .public)")
            return 0
        }
    }

    func saveSent(_ count: Int, for serverTripID: Int64) throws {
        try FileManager.default.createDirectory(at: sentURL.deletingLastPathComponent(), withIntermediateDirectories: true)
        try JSONCoding.encoder.encode(SentCount(serverTripID: serverTripID, count: count)).write(to: sentURL, options: .atomic)
    }

    // A trip stored by a build before the flag was kept has no file, and was
    // not reporting as far as a relaunch can tell.
    func loadReporting(for serverTripID: Int64) -> Bool {
        guard FileManager.default.fileExists(atPath: reportingPath) else { return false }
        do {
            let flag = try JSONCoding.decoder.decode(ReportingFlag.self, from: Data(contentsOf: reportingURL))
            return flag.serverTripID == serverTripID && flag.reporting
        } catch {
            log.error("could not read whether the trip was reporting; taking it as not: \(String(describing: error), privacy: .public)")
            return false
        }
    }

    func saveReporting(_ reporting: Bool, for serverTripID: Int64) throws {
        try FileManager.default.createDirectory(at: reportingURL.deletingLastPathComponent(), withIntermediateDirectories: true)
        try JSONCoding.encoder.encode(ReportingFlag(serverTripID: serverTripID, reporting: reporting)).write(to: reportingURL, options: .atomic)
    }

    func loadPendingEnds() throws -> [PendingTripEnd] {
        guard FileManager.default.fileExists(atPath: pendingEndsPath) else { return [] }
        do {
            return try JSONCoding.decoder.decode([PendingTripEnd].self, from: Data(contentsOf: pendingEndsURL))
        } catch {
            // A trip we cannot name is one this phone cannot end, so say so
            // rather than lose it quietly.
            log.error("could not read the pending trip ends: \(String(describing: error), privacy: .public)")
            return []
        }
    }

    func savePendingEnds(_ ends: [PendingTripEnd]) throws {
        guard !ends.isEmpty else {
            if FileManager.default.fileExists(atPath: pendingEndsPath) {
                try FileManager.default.removeItem(at: pendingEndsURL)
            }
            return
        }
        try FileManager.default.createDirectory(at: pendingEndsURL.deletingLastPathComponent(), withIntermediateDirectories: true)
        try JSONCoding.encoder.encode(ends).write(to: pendingEndsURL, options: .atomic)
    }
}

/// The marks as `active-trip-marks.json` holds them: for one trip only.
private nonisolated struct KeptMarks: Codable {
    var serverTripID: Int64
    var marks: TripMarks

    private enum CodingKeys: String, CodingKey {
        case marks
        case serverTripID = "server_trip_id"
    }
}

/// The sent count as `active-trip-sent.json` holds it: for one trip only.
private nonisolated struct SentCount: Codable {
    var serverTripID: Int64
    var count: Int

    private enum CodingKeys: String, CodingKey {
        case count
        case serverTripID = "server_trip_id"
    }
}

/// Whether a trip was reporting, as `active-trip-reporting.json` holds it: for
/// one trip only.
private nonisolated struct ReportingFlag: Codable {
    var serverTripID: Int64
    var reporting: Bool

    private enum CodingKeys: String, CodingKey {
        case reporting
        case serverTripID = "server_trip_id"
    }
}

nonisolated final class InMemoryActiveTripStore: ActiveTripStoring, @unchecked Sendable {
    private let lock = NSLock()
    private var trip: ActiveTrip?
    private var kept: KeptMarks?
    private var sent: SentCount?
    private var reporting: ReportingFlag?
    private var pendingEnds: [PendingTripEnd] = []

    init(_ initial: ActiveTrip? = nil) { trip = initial }

    func load() throws -> ActiveTrip? { lock.withLock { trip } }
    func save(_ trip: ActiveTrip) throws { lock.withLock { self.trip = trip } }
    func clear() throws {
        lock.withLock {
            trip = nil
            kept = nil
            sent = nil
            reporting = nil
        }
    }
    func loadMarks(for serverTripID: Int64) -> TripMarks {
        lock.withLock { kept?.serverTripID == serverTripID ? kept?.marks ?? [] : [] }
    }
    func saveMarks(_ marks: TripMarks, for serverTripID: Int64) throws {
        lock.withLock { kept = KeptMarks(serverTripID: serverTripID, marks: marks) }
    }
    func loadSent(for serverTripID: Int64) -> Int {
        lock.withLock { sent?.serverTripID == serverTripID ? sent?.count ?? 0 : 0 }
    }
    func saveSent(_ count: Int, for serverTripID: Int64) throws {
        lock.withLock { sent = SentCount(serverTripID: serverTripID, count: count) }
    }
    func loadReporting(for serverTripID: Int64) -> Bool {
        lock.withLock { reporting?.serverTripID == serverTripID && reporting?.reporting == true }
    }
    func saveReporting(_ reporting: Bool, for serverTripID: Int64) throws {
        lock.withLock { self.reporting = ReportingFlag(serverTripID: serverTripID, reporting: reporting) }
    }
    func loadPendingEnds() throws -> [PendingTripEnd] { lock.withLock { pendingEnds } }
    func savePendingEnds(_ ends: [PendingTripEnd]) throws { lock.withLock { pendingEnds = ends } }
}
