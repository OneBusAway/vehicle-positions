package org.onebusaway.vehicletracker.ui

import android.app.Notification
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.v2.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.onebusaway.vehicletracker.R
import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.TrackingProblem
import org.onebusaway.vehicletracker.data.TrackingState
import org.onebusaway.vehicletracker.engine.AdherenceEvaluator
import org.onebusaway.vehicletracker.engine.AdherenceThresholds
import org.onebusaway.vehicletracker.engine.GeoPoint
import org.onebusaway.vehicletracker.engine.TripGeometry
import org.onebusaway.vehicletracker.engine.TripStop
import org.onebusaway.vehicletracker.service.LocationFix
import org.onebusaway.vehicletracker.service.TrackingNotification
import org.onebusaway.vehicletracker.service.notificationText
import org.onebusaway.vehicletracker.ui.theme.AppTheme
import org.onebusaway.vehicletracker.ui.tracking.StatusArea
import org.onebusaway.vehicletracker.ui.tracking.TrackingScreenContent
import org.onebusaway.vehicletracker.ui.tracking.TrackingUiState
import org.onebusaway.vehicletracker.ui.tracking.formatClock
import org.onebusaway.vehicletracker.ui.tracking.statusCardModel
import java.time.Instant
import java.time.ZoneId
import java.time.ZonedDateTime
import kotlin.math.roundToInt

private val pacific = ZoneId.of("America/Los_Angeles")
private fun at(hour: Int, minute: Int): Instant = ZonedDateTime.of(2026, 11, 16, hour, minute, 0, 0, pacific).toInstant()

/** A straight 1 km run north with stops at 0, 500 and 1001 m, at 08:00, 08:05 and 08:10. */
private val timetabled = TripGeometry(
    tripId = "T1",
    serviceDate = "20261116",
    timezone = pacific,
    shapePoints = listOf(GeoPoint(47.6000, -122.3300), GeoPoint(47.6045, -122.3300), GeoPoint(47.6090, -122.3300)),
    stops = listOf(
        TripStop("ST1", "Stop ST1", 47.6000, -122.3300, 0.0, at(8, 0), at(8, 0)),
        TripStop("ST2", "Stop ST2", 47.6045, -122.3300, 500.0, at(8, 5), at(8, 5)),
        TripStop("ST3", "Stop ST3", 47.6090, -122.3300, 1001.0, at(8, 10), at(8, 10)),
    ),
    thresholds = AdherenceThresholds(maxShapeDistanceM = 60.0, scheduleEarlyS = 900, scheduleLateS = 5400),
    routeShortName = "7",
)

/** The same trip run from frequencies.txt, so its times are only the pattern every run follows. */
private val frequent = timetabled.copy(fromFrequencies = true)

/**
 * On a run frequencies.txt runs, neither the status card, the trip panel, the end-trip dialog nor the notification shows a
 * stop's time, before the first fix, on the route or off it: the times are the pattern's, and this run started four
 * hours after it. The timetabled trip's time does show, so the checks can see one.
 */
@RunWith(AndroidJUnit4::class)
class FrequentRunTimesTest {
    @get:Rule val compose = createComposeRule()

    private val context = InstrumentationRegistry.getInstrumentation().targetContext
    // Started a minute ago, so the trip bar's running time can't read as one of the stops' times.
    private val trip = ActiveTrip(7L, "T1", "4317", "R1", "20261116", System.currentTimeMillis() / 1000 - 60)

    /** At 12:05, between the first two stops: on the line, or 0.010° of longitude east of it, about 750 m. */
    private fun tracking(geometry: TripGeometry, offRoute: Boolean): TrackingState {
        val fix = LocationFix(
            latitude = 47.6020,
            longitude = if (offRoute) -122.3200 else -122.3300,
            bearing = 0.0,
            speed = 8.0,
            accuracy = 5.0,
            timeEpochSec = at(12, 5).epochSecond,
        )
        val adherence = requireNotNull(AdherenceEvaluator.of(geometry)).evaluate(fix, previous = null)
        return TrackingState(active = true, geometry = geometry, adherence = adherence)
    }

    private fun clock(instant: Instant) = formatClock(instant, pacific, context.resources.configuration.locales[0])

    private val patternTimes = timetabled.stops.map { clock(it.arrivalAt) }

    private fun showCard(tracking: TrackingState) {
        compose.setContent {
            AppTheme(darkTheme = false) { StatusArea(statusCardModel(tracking, trip.vehicleId), TrackingProblem.NONE, onSignIn = {}) }
        }
    }

    private fun assertNoPatternTime() {
        for (time in patternTimes) {
            compose.onAllNodesWithText(time, substring = true, useUnmergedTree = true).assertCountEquals(0)
        }
    }

    /** The whole Tracking screen, with no map behind it. */
    private fun showTracking(tracking: TrackingState) {
        compose.setContent {
            AppTheme(darkTheme = false) {
                TrackingScreenContent(
                    state = TrackingUiState(tracking = tracking, activeTrip = trip),
                    onEndTripClick = {},
                    onEndTripLocallyClick = {},
                    onDismissError = {},
                    onReauthClick = {},
                )
            }
        }
    }

    /** The card's last line on such a run: how far the next stop is, and nothing more. */
    private fun assertDistanceAndNoTime(tracking: TrackingState) {
        val metres = requireNotNull(tracking.adherence).distanceToNextStopM.roundToInt()
        compose.onNodeWithText(context.getString(R.string.tracking_adherence_distance_m, metres), useUnmergedTree = true).assertExists()
        assertNoPatternTime()
    }

    private fun notificationLine(tracking: TrackingState): String {
        val text = notificationText(tracking, trip, waiting = null)
        val built = TrackingNotification(context).buildActiveNotification(text, routeColor = null)
        return built.extras.getCharSequence(Notification.EXTRA_TEXT).toString()
    }

    @Test
    fun offTheRoute_theCardShowsHowFarTheNextStopIs_andNoTime() {
        val tracking = tracking(frequent, offRoute = true)
        showCard(tracking)

        compose.onNodeWithText(context.getString(R.string.tracking_adherence_off_route_short), useUnmergedTree = true).assertExists()
        assertDistanceAndNoTime(tracking)
    }

    @Test
    fun onTheRoute_theCardShowsHowFarTheNextStopIs_andNoTime() {
        val tracking = tracking(frequent, offRoute = false)
        showCard(tracking)

        compose.onNodeWithText(context.getString(R.string.tracking_adherence_no_schedule), useUnmergedTree = true).assertExists()
        assertDistanceAndNoTime(tracking)
    }

    @Test
    fun offTheRoute_aTimetabledTripsCard_showsTheNextStopsTime() {
        val tracking = tracking(timetabled, offRoute = true)
        showCard(tracking)

        compose.onNodeWithText(clock(requireNotNull(tracking.adherence).nextStop.arrivalAt), substring = true, useUnmergedTree = true)
            .assertExists()
    }

    @Test
    fun beforeTheFirstFix_theCardNamesTheFirstStopAndTheVehicle_andNoTime() {
        showCard(TrackingState(active = true, geometry = frequent))

        compose.onNodeWithText("Stop ST1", useUnmergedTree = true).assertExists()
        compose.onNodeWithText(context.getString(R.string.resume_bus, "4317"), useUnmergedTree = true).assertExists()
        assertNoPatternTime()
    }

    @Test
    fun beforeTheFirstFix_aTimetabledTripsCard_showsTheRunsStart() {
        showCard(TrackingState(active = true, geometry = timetabled))

        compose.onNodeWithText(clock(timetabled.stops.first().departureAt), substring = true, useUnmergedTree = true).assertExists()
    }

    @Test
    fun theTripPanelsRunRow_namesTheVehicle_andNoTime() {
        showTracking(tracking(frequent, offRoute = false))

        compose.onNodeWithText(context.getString(R.string.resume_bus, "4317"), useUnmergedTree = true).assertExists()
        assertNoPatternTime()
    }

    @Test
    fun aTimetabledTripsRunRow_showsTheRunsStart() {
        showTracking(tracking(timetabled, offRoute = false))

        val run = context.getString(R.string.tracking_fact_run_vehicle, clock(timetabled.stops.first().departureAt), "4317")
        compose.onNodeWithText(run, useUnmergedTree = true).assertExists()
    }

    @Test
    fun endingTheTrip_asksWithoutATime() {
        showTracking(tracking(frequent, offRoute = false))

        compose.onNodeWithText(context.getString(R.string.tracking_end_trip_button)).performClick()

        compose.onNodeWithText(context.resources.getQuantityString(R.plurals.tracking_end_trip_dialog_message_no_run, 0, 0)).assertExists()
        assertNoPatternTime()
    }

    @Test
    fun endingATimetabledTrip_namesItsRunByItsStart() {
        showTracking(tracking(timetabled, offRoute = false))

        compose.onNodeWithText(context.getString(R.string.tracking_end_trip_button)).performClick()

        val message = context.resources.getQuantityString(R.plurals.tracking_end_trip_dialog_message, 0, "7", clock(timetabled.stops.first().departureAt), 0)
        compose.onNodeWithText(message).assertExists()
    }

    @Test
    fun theNotification_onTheRouteOrOff_showsNoTime() {
        val reporting = context.getString(R.string.tracking_reports_reporting)

        assertEquals(reporting, notificationLine(tracking(frequent, offRoute = true)))
        assertEquals(reporting, notificationLine(tracking(frequent, offRoute = false)))
        val offTimetabled = tracking(timetabled, offRoute = true)
        val timetabledLine = notificationLine(offTimetabled)
        assertTrue(timetabledLine, timetabledLine.contains(clock(requireNotNull(offTimetabled.adherence).nextStop.arrivalAt)))
    }
}
