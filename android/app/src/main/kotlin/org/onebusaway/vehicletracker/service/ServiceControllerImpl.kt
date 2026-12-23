package org.onebusaway.vehicletracker.service

import android.content.Context
import android.content.Intent
import androidx.core.content.ContextCompat

/**
 * Real [ServiceController] backed by [LocationTrackingService]. [cancelTripNotifications] is
 * [TrackingNotification.cancel], which takes down both the ongoing notification and "Reports paused", and
 * [postResume] is [TrackingNotification.postResumeIfPermitted].
 */
class ServiceControllerImpl(
    private val context: Context,
    private val cancelTripNotifications: () -> Unit,
    private val postResume: () -> Unit,
) : ServiceController {

    override fun startTracking() {
        ContextCompat.startForegroundService(context, Intent(context, LocationTrackingService::class.java))
    }

    override fun startTrackingNewTrip() {
        ContextCompat.startForegroundService(
            context,
            Intent(context, LocationTrackingService::class.java)
                .putExtra(EXTRA_TRIP_JUST_STARTED, true),
        )
    }

    override fun stopTracking() {
        // Every end of a trip comes here, and the service's stop does not take "Reports paused" down: RestartTracking
        // posts it with no service running, and the degraded path removes the ongoing notification with the foreground
        // status, then posts it under its own id, not as the service's notification.
        cancelTripNotifications()
        // stopService avoids startService()'s IllegalStateException when stopTracking() runs after
        // TripEnder.end() suspends across a background transition, triggers LocationTrackingService.onDestroy()
        // to tear down tracking state, and is a clean no-op if no service is running (e.g., End Shift on Resume).
        context.stopService(Intent(context, LocationTrackingService::class.java))
    }

    override fun askToResume() = postResume()
}
