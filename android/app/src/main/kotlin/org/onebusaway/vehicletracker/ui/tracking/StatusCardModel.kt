package org.onebusaway.vehicletracker.ui.tracking

import org.onebusaway.vehicletracker.data.ReportsWaiting
import org.onebusaway.vehicletracker.data.TrackingState
import org.onebusaway.vehicletracker.engine.Adherence
import org.onebusaway.vehicletracker.engine.AdherenceStatus
import org.onebusaway.vehicletracker.engine.TripGeometry
import org.onebusaway.vehicletracker.engine.TripStop
import org.onebusaway.vehicletracker.ui.theme.StatusTone
import java.time.ZoneId

/**
 * What the status card says: the one answer the driver looks for, and the stop it was judged against. Decided
 * here, away from the words, so that every state can be checked without a device; the card reads the words
 * from strings.xml.
 */
internal sealed interface StatusCardModel {
    val tone: StatusTone

    /** On time, late or early: [status] is one of those three. */
    data class Adherence(
        override val tone: StatusTone,
        val status: AdherenceStatus,
        val deviationSec: Double,
        val nextStop: TripStop,
        val distanceToNextStopM: Double,
        val zone: ZoneId,
    ) : StatusCardModel {
        /**
         * The card's answer in whole minutes, positive late. The answer follows the colour: 0, On time, across the
         * whole on-time window, so a green card never says "3 min late". The stop list's vehicle row keeps the
         * exact minutes.
         */
        val answerMinutes: Int get() = if (status == AdherenceStatus.ON_TIME) 0 else deviationMinutes(deviationSec)
    }

    /** Beyond the server's schedule window, which most often means the driver picked the wrong run. */
    data class OffSchedule(
        override val tone: StatusTone,
        val deviationSec: Double,
        val nextStop: TripStop,
        val zone: ZoneId,
    ) : StatusCardModel

    /**
     * Away from the route. On a run frequencies.txt runs ([fromFrequencies]) the next stop's time is the pattern's, not
     * this run's, so neither the card nor the notification shows it.
     */
    data class OffRoute(
        override val tone: StatusTone,
        val distanceFromRouteM: Double,
        val nextStop: TripStop,
        val distanceToNextStopM: Double,
        val zone: ZoneId,
        val fromFrequencies: Boolean,
    ) : StatusCardModel

    /**
     * On the route, on a run frequencies.txt runs: its stops' times are the pattern each run follows, so there are no
     * times to judge it by or to show.
     */
    data class Unscheduled(val nextStop: TripStop, val distanceToNextStopM: Double) : StatusCardModel {
        override val tone get() = StatusTone.NEUTRAL
    }

    /**
     * No fix judged yet. The first stop and its zone are null only before the trip's shape and stops have
     * loaded; [vehicleId] is null when there is no stored trip to read it from. On a run frequencies.txt runs
     * ([fromFrequencies]) the first stop's time is the pattern's, not this run's start, so the card leaves it out.
     */
    data class WaitingForGps(
        val firstStop: TripStop?,
        val zone: ZoneId?,
        val vehicleId: String?,
        val fromFrequencies: Boolean,
    ) : StatusCardModel {
        override val tone get() = StatusTone.NEUTRAL
    }

    /** Reporting with nothing to judge against: the trip was started by an older build, or the phone lost it. */
    data object NoSchedule : StatusCardModel {
        override val tone get() = StatusTone.NEUTRAL
    }
}

internal fun statusCardModel(tracking: TrackingState, vehicleId: String?): StatusCardModel {
    val adherence = tracking.adherence
    val geometry = tracking.geometry
    return when {
        adherence != null && geometry != null -> judged(adherence, geometry)
        tracking.active && geometry == null -> StatusCardModel.NoSchedule
        else -> StatusCardModel.WaitingForGps(
            geometry?.stops?.firstOrNull(),
            geometry?.timezone,
            vehicleId,
            fromFrequencies = geometry?.fromFrequencies == true,
        )
    }
}

private fun judged(adherence: Adherence, trip: TripGeometry): StatusCardModel {
    val tone = adherenceTone(adherence)
    val zone = trip.timezone
    return when (adherence.status) {
        AdherenceStatus.ON_TIME, AdherenceStatus.EARLY, AdherenceStatus.LATE -> StatusCardModel.Adherence(
            tone = tone,
            status = adherence.status,
            deviationSec = adherence.scheduleDeviationSec,
            nextStop = adherence.nextStop,
            distanceToNextStopM = adherence.distanceToNextStopM,
            zone = zone,
        )
        AdherenceStatus.OFF_SCHEDULE -> StatusCardModel.OffSchedule(
            tone = tone,
            deviationSec = adherence.scheduleDeviationSec,
            nextStop = adherence.nextStop,
            zone = zone,
        )
        AdherenceStatus.OFF_ROUTE -> StatusCardModel.OffRoute(
            tone = tone,
            distanceFromRouteM = adherence.projection.distanceToShape,
            nextStop = adherence.nextStop,
            distanceToNextStopM = adherence.distanceToNextStopM,
            zone = zone,
            fromFrequencies = trip.fromFrequencies,
        )
        AdherenceStatus.UNSCHEDULED -> StatusCardModel.Unscheduled(adherence.nextStop, adherence.distanceToNextStopM)
    }
}

/**
 * Whether TalkBack reads the waiting line out as it goes from [before] to [now]: as it comes, as it turns between will
 * send and won't send, and as the count drops because fixes left the queue, as the backlog uploads. Not as each report
 * adds one while there is no connection, nor as a fix ages out while the phone stays offline: after a day of that,
 * either would be every report.
 */
internal fun speaksWaiting(before: ReportsWaiting?, now: ReportsWaiting): Boolean =
    before == null || before.outlook != now.outlook || (now.count < before.count && now.queued < before.queued)
