package org.onebusaway.vehicletracker.service

import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import org.onebusaway.vehicletracker.data.AppLog
import org.onebusaway.vehicletracker.data.TrackingRepository
import org.onebusaway.vehicletracker.data.TripStateStore
import java.io.IOException
import javax.inject.Inject
import javax.inject.Singleton

private const val TAG = "SentCounter"

/**
 * How many of a trip's reports the server took: those [TripReporter] sends live, and those [HistoryUploader] sends
 * after an outage. One for the whole app, as [BacklogUploadJob] uploads whether or not the trip is being tracked.
 *
 * The running trip's count is kept here rather than read off the tracking state, which the service empties as it
 * stops: a report that lands after that must not count on from 0 and save it over the trip's.
 */
@Singleton
class SentCounter @Inject constructor(
    private val tracking: TrackingRepository,
    private val tripStateStore: TripStateStore,
) {
    /** A live report and an upload can be counted at once. Under it, no count is lost and no two writes swap places. */
    private val lock = Mutex()

    /** Held to show a count, so one is never shown after [stopShowing], over the state the service then empties. */
    private val showing = Any()

    /** The trip being tracked, whose count is shown; null while none is. Guarded by [showing]. */
    private var trackedTripDbId: Long? = null
    private var count = 0

    /**
     * Takes up the trip's count where the phone kept it, and shows it: a trip resumed after the app was killed, or
     * restarted after a reboot, carries on from its count rather than from 0, as on iOS.
     */
    suspend fun carryOn(tripDbId: Long) = lock.withLock {
        count = try {
            tripStateStore.sentCount(tripDbId)
        } catch (e: IOException) {
            // DataStoreTripStateStore already falls back to 0 on I/O errors; kept as a defensive boundary for any TripStateStore.
            AppLog.w(TAG, "Could not read the sent count of trip $tripDbId", e)
            0
        }
        synchronized(showing) {
            trackedTripDbId = tripDbId
            tracking.update { it.copy(fixesSent = count) }
        }
    }

    /** The trip is no longer tracked. What is still counted for it goes to the phone's record only, not on screen. */
    fun stopShowing() = synchronized(showing) { trackedTripDbId = null }

    /**
     * Counts [reports] more of trip [tripDbId]'s that the server took, and writes the count down each time, as iOS
     * does, so the app can be killed at any moment without losing any of it. Nothing is counted for a trip that is no
     * longer the stored one.
     */
    suspend fun add(tripDbId: Long, reports: Int) {
        if (reports <= 0) return
        lock.withLock {
            try {
                val shown = synchronized(showing) {
                    (tripDbId == trackedTripDbId).also { tracked ->
                        if (tracked) {
                            count += reports
                            tracking.update { it.copy(fixesSent = count) }
                        }
                    }
                }
                if (shown) {
                    tripStateStore.saveSentCount(tripDbId, count)
                } else {
                    tripStateStore.addToSentCount(tripDbId, reports)
                }
            } catch (e: IOException) {
                // A full disk, say. Nothing above this catches it, so it would crash the app mid-trip: the count is the
                // lesser loss.
                AppLog.w(TAG, "Could not keep the sent count of trip $tripDbId", e)
            }
        }
    }
}
