package org.onebusaway.vehicletracker.data.api

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import org.onebusaway.vehicletracker.data.OccupancyStatus

@Serializable data class LoginRequest(val email: String, val password: String)

/**
 * What the server hands out at sign-in and at every refresh. It also sends `token`, a deprecated
 * copy of [accessToken] kept for clients that have not moved to `access_token` yet.
 */
@Serializable data class LoginResponse(
    @SerialName("access_token") val accessToken: String,
    @SerialName("refresh_token") val refreshToken: String,
    /** Seconds from now until [accessToken] expires. */
    @SerialName("expires_in") val expiresIn: Long,
)

@Serializable data class RefreshRequest(@SerialName("refresh_token") val refreshToken: String)

/** `POST /api/v1/auth/password`. The refresh token is this phone's: the server keeps it good while it ends every other sign-in. */
@Serializable data class ChangePasswordRequest(
    @SerialName("current_password") val currentPassword: String,
    @SerialName("new_password") val newPassword: String,
    @SerialName("refresh_token") val refreshToken: String,
)

@Serializable data class VehicleDto(val id: String, val label: String)

@Serializable data class StartTripRequest(
    @SerialName("vehicle_id") val vehicleId: String,
    @SerialName("route_id") val routeId: String,
    @SerialName("gtfs_trip_id") val gtfsTripId: String,
)

@Serializable data class TripDto(
    val id: Long,
    @SerialName("vehicle_id") val vehicleId: String,
    @SerialName("route_id") val routeId: String,
    @SerialName("gtfs_trip_id") val gtfsTripId: String,
)

/**
 * [endTime] is when the driver ended a trip ended on this phone only, as an RFC 3339 time, so the server ends it then
 * rather than when it hears. Left out of the JSON when null, as a server from before it refuses the field.
 */
@Serializable data class EndTripRequest(@SerialName("trip_id") val tripId: Long, @SerialName("end_time") val endTime: String? = null)

/** A page of the driver's own trips (`GET /api/v1/trips`), newest first, the running one included. */
@Serializable data class MyTripsPageDto(
    @SerialName("has_more") val hasMore: Boolean,
    val trips: List<MyTripDto>,
)

/** One of the driver's own trips. [route] and [headsign] are the schedule's as it is now. */
@Serializable data class MyTripDto(
    val id: Long,
    @SerialName("vehicle_id") val vehicleId: String,
    /** Empty for a trip started with its GTFS trip alone. */
    @SerialName("route_id") val routeId: String,
    /** Null when the schedule no longer has the trip's route. */
    val route: MyTripRouteDto? = null,
    /** Empty when the schedule gives none. */
    val headsign: String = "",
    /** RFC 3339 with an offset, as Go writes it: with as many fractional digits as it has. */
    @SerialName("start_time") val startTime: String,
    /** Left out while the trip runs. */
    @SerialName("end_time") val endTime: String? = null,
)

@Serializable data class MyTripRouteDto(
    @SerialName("short_name") val shortName: String,
    @SerialName("long_name") val longName: String,
    val color: String,
    @SerialName("text_color") val textColor: String,
)

/** Where the agency's offline street map is; [pmtilesUrl] is null when the agency has none. */
@Serializable data class MapConfigDto(@SerialName("pmtiles_url") val pmtilesUrl: String? = null)

/** What the agency sets for its drivers. [privacyPolicyUrl] is null when it has no privacy policy link. */
@Serializable data class AgencyDto(@SerialName("privacy_policy_url") val privacyPolicyUrl: String? = null)

@Serializable data class LocationReportDto(
    @SerialName("vehicle_id") val vehicleId: String,
    /** GTFS trip_id; null (omitted on the wire) when the driver only knows the route. */
    @SerialName("trip_id") val tripId: String? = null,
    @SerialName("route_id") val routeId: String,
    @SerialName("start_date") val startDate: String,
    val latitude: Double,
    val longitude: Double,
    val bearing: Double? = null,
    val speed: Double? = null,
    val accuracy: Double? = null,
    val timestamp: Long,
    /**
     * How full the driver says the vehicle is; null (omitted on the wire) when they have not said. The feed keeps only
     * what the latest report says, so a report without it clears it there.
     */
    @SerialName("occupancy_status") val occupancyStatus: OccupancyStatus? = null,
    /**
     * The server's id of the trip the fix was taken on, which the phone keeps with a queued fix so it counts for that
     * trip once uploaded: the same GTFS trip can be run twice. Only ever in the queue's file, never on the wire, as the
     * server refuses a field it does not know. Null for a fix queued before this was kept.
     */
    @SerialName("local_trip_db_id") val tripDbId: Long? = null,
)

/**
 * One fix in a history upload: a [LocationReportDto] without the vehicle, which the batch names once, and without its
 * occupancy or the phone's own trip id, which the history endpoint does not take: it refuses a field it does not know
 * with a 400.
 */
@Serializable data class HistoryPointDto(
    @SerialName("trip_id") val tripId: String? = null,
    @SerialName("route_id") val routeId: String,
    @SerialName("start_date") val startDate: String,
    val latitude: Double,
    val longitude: Double,
    val bearing: Double? = null,
    val speed: Double? = null,
    val accuracy: Double? = null,
    val timestamp: Long,
)

/** `POST /api/v1/locations/history`: fixes recorded offline, stored for history only. */
@Serializable data class LocationHistoryDto(
    @SerialName("vehicle_id") val vehicleId: String,
    val points: List<HistoryPointDto>,
)

/**
 * The answer to a history upload: how many of the batch's fixes the server skipped, as [invalid] or as too coarse
 * ([ignored]). It has the rest. Its `saved` is left out here, as that is only those newly stored: a fix whose report or
 * upload got through before, with the answer lost on the way back, is not in it.
 */
@Serializable data class HistoryUploadedDto(val invalid: Int = 0, val ignored: Int = 0)

fun LocationReportDto.toHistoryPoint() = HistoryPointDto(
    tripId = tripId, routeId = routeId, startDate = startDate,
    latitude = latitude, longitude = longitude, bearing = bearing, speed = speed, accuracy = accuracy,
    timestamp = timestamp,
)

/** One route from the schedule catalog (`GET /api/v1/gtfs/routes`). */
@Serializable data class RouteDto(
    val id: String,
    @SerialName("short_name") val shortName: String,
    @SerialName("long_name") val longName: String,
    /** GTFS hex colour without a leading `#`, or "" when the feed omits it. */
    val color: String,
    @SerialName("text_color") val textColor: String,
    val type: Int,
)

@Serializable data class RoutesResponse(val routes: List<RouteDto>)

/**
 * One run of a route on a service date. [startsAt] and [endsAt] stay as they arrived — RFC 3339
 * with a zone offset — because only the screen that displays them knows which zone to read them
 * in; see `clockTime` in `ui/runs/HighlightedRun.kt`. [shortName] (GTFS's `trip_short_name`, a
 * run or train number) and [blockId] are "" when the feed gives none, and also when the server
 * predates them, so a newer app still loads an older server's runs. [fromFrequencies] is set when frequencies.txt runs
 * the trip, by headway or at exact times: [startsAt] and [endsAt] are then the pattern's, not any one run's. False from
 * a server that predates it.
 */
@Serializable data class TripSummaryDto(
    val id: String,
    val headsign: String,
    @SerialName("direction_id") val directionId: Int? = null,
    @SerialName("starts_at") val startsAt: String,
    @SerialName("ends_at") val endsAt: String,
    @SerialName("first_stop") val firstStop: String,
    @SerialName("last_stop") val lastStop: String,
    @SerialName("short_name") val shortName: String = "",
    @SerialName("block_id") val blockId: String = "",
    @SerialName("from_frequencies") val fromFrequencies: Boolean = false,
)

@Serializable data class RouteTripsDto(
    @SerialName("route_id") val routeId: String,
    @SerialName("service_date") val serviceDate: String,
    val timezone: String,
    val trips: List<TripSummaryDto>,
)

/**
 * One run as `GET /api/v1/gtfs/trips/{trip_id}` serves it: its shape, its stops with absolute
 * scheduled times, and the adherence thresholds the server applies. The times stay as they
 * arrived, for the reason [TripSummaryDto] gives; `CatalogRepository.trip` resolves them.
 */
@Serializable data class TripGeometryDto(
    val id: String,
    @SerialName("route_id") val routeId: String,
    val headsign: String,
    @SerialName("direction_id") val directionId: Int? = null,
    @SerialName("service_date") val serviceDate: String,
    val timezone: String,
    val route: TripRouteDto,
    val shape: ShapeDto,
    val stops: List<TripStopDto>,
    val thresholds: AdherenceThresholdsDto,
    /**
     * True when frequencies.txt runs the trip: its stops' times are then the pattern each run follows, not the times
     * of the run a vehicle is on. False from a server that predates it.
     */
    @SerialName("from_frequencies") val fromFrequencies: Boolean = false,
)

@Serializable data class TripRouteDto(
    @SerialName("short_name") val shortName: String,
    @SerialName("long_name") val longName: String,
    val color: String,
    @SerialName("text_color") val textColor: String,
)

@Serializable data class ShapeDto(
    @SerialName("length_m") val lengthM: Double,
    /** `[lat, lon]` pairs in shape order. */
    val points: List<List<Double>>,
    /**
     * True when the feed gives the trip no shape and the server drew this one as straight lines through its stops.
     * False from a server that predates it, which leaves such trips out of the catalog.
     */
    @SerialName("from_stops") val fromStops: Boolean = false,
)

@Serializable data class TripStopDto(
    val id: String,
    val name: String,
    val sequence: Int,
    val lat: Double,
    val lon: Double,
    @SerialName("along_shape_m") val alongShapeM: Double,
    @SerialName("arrival_at") val arrivalAt: String,
    @SerialName("departure_at") val departureAt: String,
)

@Serializable data class AdherenceThresholdsDto(
    @SerialName("max_shape_distance_m") val maxShapeDistanceM: Double,
    @SerialName("schedule_early_s") val scheduleEarlyS: Int,
    @SerialName("schedule_late_s") val scheduleLateS: Int,
)
