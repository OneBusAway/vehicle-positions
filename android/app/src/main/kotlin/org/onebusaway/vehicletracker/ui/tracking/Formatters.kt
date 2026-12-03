package org.onebusaway.vehicletracker.ui.tracking

import androidx.annotation.PluralsRes
import androidx.compose.runtime.Composable
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import org.onebusaway.vehicletracker.R
import org.onebusaway.vehicletracker.data.TrackingProblem
import org.onebusaway.vehicletracker.data.WaitingOutlook
import org.onebusaway.vehicletracker.engine.Adherence
import org.onebusaway.vehicletracker.engine.AdherenceStatus
import org.onebusaway.vehicletracker.ui.runs.clockTime
import org.onebusaway.vehicletracker.ui.theme.StatusTone
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle
import java.util.Locale
import kotlin.math.abs
import kotlin.math.roundToInt

// Text the driver reads at a glance, ported from `ios/VehicleTracker/UI/Formatters.swift`: the
// arithmetic in plain functions, the words from strings.xml.

private const val SECONDS_PER_MINUTE = 60.0
private const val METRES_PER_KILOMETRE = 1000.0

/** Whole minutes off schedule, rounded to the nearest minute, and 0 within a minute either way. Positive is late. */
internal fun deviationMinutes(seconds: Double): Int {
    if (abs(seconds) < SECONDS_PER_MINUTE) return 0
    val minutes = (abs(seconds) / SECONDS_PER_MINUTE).roundToInt()
    return if (seconds > 0) minutes else -minutes
}

/** OneBusAway's convention (spec §5.5): green on time, red early, blue late, grey off route. */
internal fun adherenceTone(adherence: Adherence): StatusTone = when (adherence.status) {
    AdherenceStatus.ON_TIME -> StatusTone.ON_TIME
    AdherenceStatus.EARLY -> StatusTone.EARLY
    AdherenceStatus.LATE -> StatusTone.LATE
    AdherenceStatus.OFF_SCHEDULE -> if (adherence.scheduleDeviationSec < 0) StatusTone.EARLY else StatusTone.LATE
    AdherenceStatus.OFF_ROUTE, AdherenceStatus.UNSCHEDULED -> StatusTone.NEUTRAL
}

/**
 * The ring round the vehicle, on the map and in the stop list: grey before the first fix, while the position is
 * paused (no GPS, which location turned off gives too) and while signed out, otherwise the fix's tone. The card
 * keeps its last answer through both; the grey ring shows that position is no longer live.
 */
internal fun vehicleTone(adherence: Adherence?, problem: TrackingProblem): StatusTone = when (problem) {
    TrackingProblem.NO_GPS, TrackingProblem.AUTH_EXPIRED -> StatusTone.NEUTRAL
    TrackingProblem.NONE, TrackingProblem.NO_NETWORK, TrackingProblem.CLOCK_SKEW, TrackingProblem.REPORTS_REFUSED,
    TrackingProblem.SERVER_ERROR,
    ->
        adherence?.let(::adherenceTone) ?: StatusTone.NEUTRAL
}

/**
 * A schedule time as the agency's clock shows it, in the same short style as the run list. The
 * zone is the trip's, never the device's: a phone set to the wrong zone still has to read the
 * agency's 07:12. The [locale] is the app's language, which a composable reads from LocalLocale so
 * the time is written again when the language changes.
 */
internal fun formatClock(instant: Instant, zone: ZoneId, locale: Locale): String =
    DateTimeFormatter.ofLocalizedTime(FormatStyle.SHORT).withLocale(locale).format(clockTime(instant, zone))

/** The trip's running time, "05:12" or "1:02:05", in the digits of [locale], the app's language. */
internal fun formatDuration(totalSeconds: Long, locale: Locale): String {
    val s = totalSeconds.coerceAtLeast(0)
    val hours = s / 3600
    val minutes = (s % 3600) / 60
    val seconds = s % 60
    return if (hours > 0) {
        String.format(locale, "%d:%02d:%02d", hours, minutes, seconds)
    } else {
        String.format(locale, "%02d:%02d", minutes, seconds)
    }
}

/** "On time" within a minute, otherwise whole minutes late or early. */
@Composable
internal fun deviationText(seconds: Double): String = minutesText(deviationMinutes(seconds))

/** "On time" at 0, otherwise [minutes] late, or early when negative. */
@Composable
internal fun minutesText(minutes: Int): String =
    when {
        minutes > 0 -> pluralStringResource(R.plurals.tracking_adherence_minutes_late, minutes, minutes)
        minutes < 0 -> pluralStringResource(R.plurals.tracking_adherence_minutes_early, -minutes, -minutes)
        else -> stringResource(R.string.tracking_adherence_on_time)
    }

/** Whole metres below a kilometre, kilometres to one decimal place from there. */
@Composable
internal fun distanceText(metres: Double): String =
    if (metres < METRES_PER_KILOMETRE) {
        stringResource(R.string.tracking_adherence_distance_m, metres.roundToInt())
    } else {
        stringResource(R.string.tracking_adherence_distance_km, metres / METRES_PER_KILOMETRE)
    }

/** The waiting line's words, on the status card and in the notification: how many, and what happens to them. */
@PluralsRes
internal fun waitingWords(outlook: WaitingOutlook): Int = when (outlook) {
    WaitingOutlook.WILL_SEND -> R.plurals.tracking_waiting
    WaitingOutlook.NEVER -> R.plurals.tracking_waiting_never
}
