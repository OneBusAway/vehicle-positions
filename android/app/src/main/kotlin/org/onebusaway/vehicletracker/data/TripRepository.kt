package org.onebusaway.vehicletracker.data

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.first
import org.onebusaway.vehicletracker.data.api.EndTripRequest
import org.onebusaway.vehicletracker.data.api.StartTripRequest
import org.onebusaway.vehicletracker.data.api.TrackerApiProvider
import org.onebusaway.vehicletracker.di.EpochSecondsClock
import retrofit2.HttpException
import java.time.Instant
import javax.inject.Inject

private const val TAG = "TripRepository"

class TripRepository @Inject constructor(
    private val apiProvider: TrackerApiProvider,
    private val tripStateStore: TripStateStore,
    private val vehiclePrefsStore: VehiclePrefsStore,
    private val sessionStore: SessionStore,
    @param:EpochSecondsClock private val clock: () -> Long,
) {
    /**
     * [serviceDate] is the catalog's own `service_date` for the run, YYYYMMDD, and not the
     * device's calendar date: a run scheduled past midnight belongs to the service date before
     * it, and a phone in another timezone can be a day out besides. It is what the feed's
     * `TripDescriptor.start_date` ends up carrying.
     *
     * `apiProvider.get()` is called here (not injected as a resolved `TrackerApi`) so that a
     * missing server URL — a cold start racing session restore — surfaces as `Result.failure`
     * instead of an uncaught exception during construction.
     */
    suspend fun start(
        vehicleId: String,
        routeId: String,
        gtfsTripId: String,
        serviceDate: String,
    ): Result<ActiveTrip> {
        val session = sessionStore.session.first()
        endUnconfirmedTrips(session).onFailure { return Result.failure(it) }
        return startTrip(vehicleId, routeId, gtfsTripId, serviceDate, session.driverId, session.serverUrl)
    }

    private suspend fun startTrip(
        vehicleId: String,
        routeId: String,
        gtfsTripId: String,
        serviceDate: String,
        driverId: String?,
        serverUrl: String?,
    ): Result<ActiveTrip> = try {
        val cleanedTripId = gtfsTripId.trim()
        val cleanedRouteId = routeId.trim()
        val trip = apiProvider.get().startTrip(StartTripRequest(vehicleId, cleanedRouteId, cleanedTripId))
        val startedAt = clock()
        val activeTrip = ActiveTrip(
            tripDbId = trip.id,
            gtfsTripId = cleanedTripId,
            vehicleId = vehicleId,
            routeId = cleanedRouteId,
            startDate = serviceDate,
            startedAtEpochSec = startedAt,
            driverId = driverId,
            serverUrl = serverUrl,
        )
        try {
            tripStateStore.saveActiveTrip(activeTrip)
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            endUnsavedTrip(trip.id)
            throw e
        }
        recordLocally("recent route") { tripStateStore.addRecentRoute(cleanedRouteId) }
        // Recorded here rather than when the driver taps a vehicle: a tap they back out of
        // is not a use, and recents full of abandoned taps make the picker worse.
        recordLocally("recent vehicle") { vehiclePrefsStore.recordUse(vehicleId) }
        Result.success(activeTrip)
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        Result.failure(mapStartTripError(e))
    }

    /**
     * Ends trip [tripDbId], which the server started but the phone could not save, as far as it can. Left open, it
     * would have the server refuse every start of the driver's with a 409 for a trip the phone knows nothing of.
     */
    private suspend fun endUnsavedTrip(tripDbId: Long) {
        try {
            sendEnd(tripDbId)
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            AppLog.w(TAG, "Could not end trip $tripDbId, which the phone could not save", e)
        }
    }

    /** Sends this driver's pending ends while the token still works: sign-out is the last chance to. */
    suspend fun sendUnconfirmedEnds(): Result<Unit> = endUnconfirmedTrips(sessionStore.session.first())

    suspend fun end(tripDbId: Long): Result<Unit> = try {
        sendEnd(tripDbId)
        tripStateStore.clearActiveTrip()
        Result.success(Unit)
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        Result.failure(mapHttpError(e))
    }

    /**
     * Sends the end of every trip this driver ended on this phone only, in the order they were
     * stored: the server still has the driver's trip open, and refuses every start until it hears.
     * Each is cleared as soon as its own end is confirmed. If one fails the start fails too, as it
     * would have been refused anyway, with [ApiError.PreviousTripNotEnded] so the driver is told
     * which trip is stuck, and the ends not yet confirmed are kept for the next start. Other
     * drivers' ends, and ends of trips open on another server, are left for them
     * ([UnconfirmedEnd.belongsTo]): their open trips do not block this driver's start here. A 401
     * is passed on as [ApiError.Unauthorized], because the session is over rather than the trip
     * stuck: the ends stay stored for that driver's next sign-in.
     */
    private suspend fun endUnconfirmedTrips(session: Session): Result<Unit> = try {
        tripStateStore.unconfirmedEnds.first()
            .filter { it.belongsTo(session.driverId, session.serverUrl) }
            .forEach { pending ->
                sendEnd(pending.tripDbId, pending.endedAtEpochSec)
                tripStateStore.clearUnconfirmedEnd(pending.tripDbId)
            }
        Result.success(Unit)
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        AppLog.w(TAG, "Could not end a trip ended on this phone only", e)
        Result.failure(if (mapHttpError(e) is ApiError.Unauthorized) ApiError.Unauthorized else ApiError.PreviousTripNotEnded)
    }

    /**
     * Ends trip [tripDbId], at [endedAtEpochSec] for one ended on this phone only, or now. A 404
     * means the server has no open trip of this driver's under that id, which is what the end was
     * for: usually an earlier end got through and only its reply was lost. A server from before
     * `end_time` refuses it with a 400 that names it: the end goes again without it, and the trip
     * ends when the server hears, as it did before.
     */
    private suspend fun sendEnd(tripDbId: Long, endedAtEpochSec: Long? = null) {
        val endTime = endedAtEpochSec?.let { Instant.ofEpochSecond(it).toString() }
        try {
            apiProvider.get().endTrip(EndTripRequest(tripDbId, endTime))
        } catch (e: HttpException) {
            when {
                e.code() == 404 -> Unit
                endTime != null && e.code() == 400 && e.errorText()?.contains("end_time") == true -> {
                    AppLog.w(TAG, "The server can't take when trip $tripDbId ended; sending its end without it")
                    sendEnd(tripDbId)
                }
                else -> throw e
            }
        }
    }
}

/**
 * Runs a local bookkeeping write that must not be allowed to fail what it follows. By the time a
 * trip's writes run the trip is already active on the server, so letting a disk error reach the
 * caller would report a started trip as a failure, and the driver's retry would come back 409.
 * Cancellation still propagates.
 */
internal suspend fun recordLocally(what: String, write: suspend () -> Unit) {
    try {
        write()
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        AppLog.w(TAG, "Could not record $what", e)
    }
}
