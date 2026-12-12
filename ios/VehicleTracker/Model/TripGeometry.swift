import Foundation

/// One trip as `GET /api/v1/gtfs/trips/{trip_id}` serves it (spec §4.3): the
/// shape, the stops with absolute scheduled times, and the adherence
/// thresholds the server applies, so the phone judges by the same numbers.
nonisolated struct TripGeometry: Sendable, Codable, Equatable, Identifiable {
    var id: String
    var routeID: String
    var headsign: String
    var directionID: Int?
    var serviceDate: String
    var timezone: String
    var route: RouteSummary
    var shape: ShapePayload
    var stops: [TripStop]
    var thresholds: AdherenceThresholds
    /// A run frequencies.txt runs, by headway or at exact times: the stops'
    /// times are the pattern every run follows, not this run's, so nothing is
    /// judged against them or shown.
    var fromFrequencies = false

    /// The shape as coordinates; malformed pairs are dropped.
    var shapePoints: [GeoPoint] {
        shape.points.compactMap { $0.count == 2 ? GeoPoint($0[0], $0[1]) : nil }
    }

    private enum CodingKeys: String, CodingKey {
        case id, headsign, timezone, route, shape, stops, thresholds
        case routeID = "route_id"
        case directionID = "direction_id"
        case serviceDate = "service_date"
        case fromFrequencies = "from_frequencies"
    }
}

extension TripGeometry {
    /// `from_frequencies` is false when absent: a server from before it, and
    /// a trip stored by an older build. In an extension, so the memberwise
    /// init stays.
    nonisolated init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        id = try container.decode(String.self, forKey: .id)
        routeID = try container.decode(String.self, forKey: .routeID)
        headsign = try container.decode(String.self, forKey: .headsign)
        directionID = try container.decodeIfPresent(Int.self, forKey: .directionID)
        serviceDate = try container.decode(String.self, forKey: .serviceDate)
        timezone = try container.decode(String.self, forKey: .timezone)
        route = try container.decode(RouteSummary.self, forKey: .route)
        shape = try container.decode(ShapePayload.self, forKey: .shape)
        stops = try container.decode([TripStop].self, forKey: .stops)
        thresholds = try container.decode(AdherenceThresholds.self, forKey: .thresholds)
        fromFrequencies = try container.decodeIfPresent(Bool.self, forKey: .fromFrequencies) ?? false
    }
}

extension TripGeometry {
    /// The route as its badge names it: the short name, or the route's id for
    /// a feed that gives none (Android's `RouteBadgeModel.forTrip`).
    nonisolated var badgeName: String { route.shortName.isEmpty ? routeID : route.shortName }
}

nonisolated struct RouteSummary: Sendable, Codable, Equatable {
    var shortName: String
    var longName: String
    /// Hex without '#', as in routes.txt; empty when the feed gives none.
    var color: String
    var textColor: String

    private enum CodingKeys: String, CodingKey {
        case color
        case shortName = "short_name"
        case longName = "long_name"
        case textColor = "text_color"
    }
}

nonisolated struct ShapePayload: Sendable, Codable, Equatable {
    var lengthM: Double
    /// [lat, lon] pairs in shape order.
    var points: [[Double]]
    /// The feed gives the trip no shape, and the server drew this one as
    /// straight lines through its stops. The route curves away from those
    /// lines between stops, so a fix is never off route by its distance from
    /// them.
    var fromStops = false

    private enum CodingKeys: String, CodingKey {
        case points
        case lengthM = "length_m"
        case fromStops = "from_stops"
    }
}

extension ShapePayload {
    /// `from_stops` is false when absent: a server from before it leaves such
    /// trips out of the catalog, and a trip stored by an older build has a
    /// shape from the feed. In an extension, so the memberwise init stays.
    nonisolated init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        lengthM = try container.decode(Double.self, forKey: .lengthM)
        points = try container.decode([[Double]].self, forKey: .points)
        fromStops = try container.decodeIfPresent(Bool.self, forKey: .fromStops) ?? false
    }
}

nonisolated struct TripStop: Sendable, Codable, Equatable, Identifiable {
    var id: String
    var name: String
    var sequence: Int
    var lat: Double
    var lon: Double
    var alongShapeM: Double
    var arrivalAt: Date
    var departureAt: Date

    var coordinate: GeoPoint { GeoPoint(lat, lon) }

    private enum CodingKeys: String, CodingKey {
        case id, name, sequence, lat, lon
        case alongShapeM = "along_shape_m"
        case arrivalAt = "arrival_at"
        case departureAt = "departure_at"
    }
}

nonisolated struct AdherenceThresholds: Sendable, Codable, Equatable {
    var maxShapeDistanceM: Double
    var scheduleEarlyS: Int
    var scheduleLateS: Int

    private enum CodingKeys: String, CodingKey {
        case maxShapeDistanceM = "max_shape_distance_m"
        case scheduleEarlyS = "schedule_early_s"
        case scheduleLateS = "schedule_late_s"
    }
}
