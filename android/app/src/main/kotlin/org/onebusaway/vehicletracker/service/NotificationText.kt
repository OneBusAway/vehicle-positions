package org.onebusaway.vehicletracker.service

import android.os.Build
import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.ReportsWaiting
import org.onebusaway.vehicletracker.data.TrackingProblem
import org.onebusaway.vehicletracker.data.TrackingState
import org.onebusaway.vehicletracker.engine.TripStop
import org.onebusaway.vehicletracker.ui.tracking.StatusCardModel
import org.onebusaway.vehicletracker.ui.tracking.deviationMinutes
import org.onebusaway.vehicletracker.ui.tracking.statusCardModel
import java.time.ZoneId
import kotlin.math.ceil
import kotlin.math.floor

/** The status card's answer, as the notification's title says it. */
internal sealed interface NotificationStatus {
    /** Whole minutes off schedule, as the card rounds them: positive is late, 0 is on time. */
    data class Minutes(val late: Int) : NotificationStatus
    data object OffRoute : NotificationStatus
    data object WaitingForGps : NotificationStatus
    data object NoSchedule : NotificationStatus
}

/** What the chip in the status bar says beside its icon, where Android shows the trip as a Live Update. */
internal sealed interface NotificationChip {
    /** The title's minutes, positive late. Never 0, which is on time. */
    data class Minutes(val late: Int) : NotificationChip

    /** Off the route, or a problem the notification names. */
    data object Attention : NotificationChip

    data object OnTime : NotificationChip

    /** Waiting for GPS, or no schedule to compare with. */
    data object NoAnswer : NotificationChip
}

/** The longest route names that can still be read in the badge, and in the status bar in place of the app's icon. */
private const val BADGE_NAME_MAX = 5
private const val CHIP_NAME_MAX = 3

/** The length of the notification's bar, which ends at the trip's last stop. */
internal const val ROUTE_PROGRESS_MAX = 100

/**
 * Where the [vehicle] and the stop it reaches next are on the notification's bar, out of [ROUTE_PROGRESS_MAX]. In
 * steps that size, so the bar has the notification posted again about a hundred times in a trip, not at every fix.
 * [nextStop] is null once the vehicle is at the last stop, and stays so if it then drives back.
 */
internal data class RouteProgress(val vehicle: Int, val nextStop: Int?)

/**
 * What the tracking notification says, decided here and worded from strings.xml by [TrackingNotification]:
 * "Route 7 · On time" over "Next 3rd Ave & Seneca St · 7:18 AM · Reporting", or over the problem in place of the
 * reporting line. [route] is null before the stored trip has been read. [waiting] is the reports waiting on the phone,
 * said in place of that line, and is null when there are none or a problem needs saying instead. [progress] is null
 * with nothing to place the vehicle on, and below Android 16, which has no bar to show it on. [headsign] is where the
 * trip goes, null when the feed doesn't say. Two of these are equal exactly when the notification would look the same,
 * so the service posts only when it changes.
 */
internal data class NotificationText(
    val route: String?,
    val status: NotificationStatus,
    val nextStop: TripStop?,
    val zone: ZoneId?,
    val problem: TrackingProblem,
    val waiting: ReportsWaiting?,
    val progress: RouteProgress? = null,
    val headsign: String? = null,
) {
    /** The route's name where the badge can show it, or null when it is too long to read there. */
    val badgeName: String? get() = route?.takeIf { it.length <= BADGE_NAME_MAX }

    /** The route's name where it can stand in for the app's icon in the status bar. */
    val chipName: String? get() = route?.takeIf { it.length <= CHIP_NAME_MAX }

    val chip: NotificationChip
        get() = when {
            problem != TrackingProblem.NONE || status == NotificationStatus.OffRoute -> NotificationChip.Attention
            status is NotificationStatus.Minutes -> if (status.late == 0) NotificationChip.OnTime else NotificationChip.Minutes(status.late)
            else -> NotificationChip.NoAnswer
        }
}

/**
 * The notification has one line. The reports waiting take it from the next stop, and from No connection as the more
 * useful of the two while offline. Any other problem keeps it: it says why reports aren't getting through.
 */
private val WAITING_LINE_PROBLEMS = setOf(TrackingProblem.NONE, TrackingProblem.NO_NETWORK)

internal fun notificationText(
    tracking: TrackingState,
    trip: ActiveTrip?,
    waiting: ReportsWaiting?,
    sdk: Int = Build.VERSION.SDK_INT,
): NotificationText {
    val model = statusCardModel(tracking, trip?.vehicleId)
    val status = when (model) {
        is StatusCardModel.Adherence -> NotificationStatus.Minutes(model.answerMinutes)
        is StatusCardModel.OffSchedule -> NotificationStatus.Minutes(deviationMinutes(model.deviationSec))
        // Without the distance, which changes with every fix.
        is StatusCardModel.OffRoute -> NotificationStatus.OffRoute
        is StatusCardModel.WaitingForGps -> NotificationStatus.WaitingForGps
        is StatusCardModel.Unscheduled, StatusCardModel.NoSchedule -> NotificationStatus.NoSchedule
    }
    val (nextStop, zone) = if (model.arrived) null to null else when (model) {
        is StatusCardModel.Adherence -> model.nextStop to model.zone
        is StatusCardModel.OffSchedule -> model.nextStop to model.zone
        // The line gives the next stop's time, which on a run frequencies.txt runs is the pattern's.
        is StatusCardModel.OffRoute -> if (model.fromFrequencies) null to null else model.nextStop to model.zone
        else -> null to null
    }
    return NotificationText(
        route = tracking.geometry?.routeShortName?.takeIf { it.isNotBlank() } ?: trip?.routeId,
        status = status,
        nextStop = nextStop,
        zone = zone,
        problem = tracking.problem,
        waiting = waiting.takeIf { tracking.problem in WAITING_LINE_PROBLEMS },
        progress = if (sdk >= Build.VERSION_CODES.BAKLAVA) routeProgress(tracking) else null,
        headsign = tracking.geometry?.headsign?.takeIf { it.isNotBlank() },
    )
}

/**
 * Off the route it is where the vehicle was matched to, as on the map. Null before the first fix, and on a trip whose
 * last stop is no distance along the route.
 */
private fun routeProgress(tracking: TrackingState): RouteProgress? {
    val adherence = tracking.adherence ?: return null
    val lastStopM = tracking.geometry?.stops?.lastOrNull()?.alongShapeM?.takeIf { it > 0 } ?: return null
    fun onBar(alongShapeM: Double) = alongShapeM / lastStopM * ROUTE_PROGRESS_MAX
    // Down for the vehicle and up for the stop, so the vehicle never shows at a stop it hasn't reached.
    val vehicle = floor(onBar(adherence.projection.alongShape)).toInt().coerceIn(0, ROUTE_PROGRESS_MAX)
    val nextStop = ceil(onBar(adherence.nextStop.alongShapeM)).toInt().coerceIn(0, ROUTE_PROGRESS_MAX)
    return RouteProgress(vehicle, nextStop.takeIf { it > vehicle && !tracking.reachedLastStop })
}
