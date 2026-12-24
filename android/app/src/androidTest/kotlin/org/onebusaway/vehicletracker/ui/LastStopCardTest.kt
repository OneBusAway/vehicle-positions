package org.onebusaway.vehicletracker.ui

import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Spacer
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.geometry.Rect
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.DeviceConfigurationOverride
import androidx.compose.ui.test.FontScale
import androidx.compose.ui.test.ForcedSize
import androidx.compose.ui.test.LayoutDirection
import androidx.compose.ui.test.SemanticsMatcher.Companion.expectValue
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.SemanticsNodeInteractionsProvider
import androidx.compose.ui.test.assert
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.v2.createComposeRule
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.then
import androidx.compose.ui.unit.DpSize
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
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
import org.onebusaway.vehicletracker.data.TripMark
import org.onebusaway.vehicletracker.ui.theme.AppTheme
import org.onebusaway.vehicletracker.ui.tracking.LastStopActions
import org.onebusaway.vehicletracker.ui.tracking.LastStopCard
import org.onebusaway.vehicletracker.ui.tracking.TrackingScreenContent
import org.onebusaway.vehicletracker.ui.tracking.TrackingUiState

/** The last stop card's End trip: the higher of the two on Tracking, as the trip bar has one at the bottom. */
internal fun SemanticsNodeInteractionsProvider.lastStopEndTrip(words: String): SemanticsNodeInteraction {
    val buttons = onAllNodes(hasText(words) and hasClickAction())
    val tops = buttons.fetchSemanticsNodes().map { it.boundsInRoot.top }
    assertEquals("the card's and the trip bar's", 2, tops.size)
    return buttons[tops.indexOf(tops.min())]
}

/** The card Tracking shows at the last stop: what it does, what it leaves in place, and how it fits. */
@RunWith(AndroidJUnit4::class)
class LastStopCardTest {
    @get:Rule val compose = createComposeRule()

    private val context = InstrumentationRegistry.getInstrumentation().targetContext
    private val title = context.getString(R.string.tracking_last_stop_title)
    private val endTrip = context.getString(R.string.tracking_end_trip_button)
    private val keepGoing = context.getString(R.string.tracking_end_trip_dialog_cancel)
    private val statusLine = context.getString(R.string.tracking_adherence_no_schedule_detail)

    private val trip = ActiveTrip(7L, "T1", "4317", "R1", "20260902", 100L)
    private val driving = TrackingUiState(tracking = TrackingState(active = true), activeTrip = trip)
    private val arrived = driving.copy(tracking = driving.tracking.copy(marks = setOf(TripMark.REACHED_LAST_STOP)))

    private var state by mutableStateOf(driving)
    private var mapPadding: PaddingValues? = null
    private var ends = 0
    private var keeps = 0

    private fun showTracking() = compose.setContent {
        AppTheme(darkTheme = false) {
            TrackingScreenContent(
                state = state,
                onEndTripClick = { ends++ },
                onEndTripLocallyClick = {},
                onDismissError = {},
                onReauthClick = {},
                onKeepGoingClick = { keeps++ },
                map = { modifier, padding, _ ->
                    mapPadding = padding
                    Spacer(modifier)
                },
            )
        }
    }

    private fun show(next: TrackingUiState) {
        compose.runOnIdle { state = next }
        compose.waitForIdle()
    }

    private fun shows(words: String) = compose.onAllNodes(hasText(words)).fetchSemanticsNodes().isNotEmpty()

    private fun bounds(words: String): Rect = compose.onNode(hasText(words)).fetchSemanticsNode().boundsInRoot

    @Test
    fun itsButtonsActAtOnce_andTheTripBarsEndTripStillAsks() {
        showTracking()
        show(arrived)

        compose.onNode(hasText(keepGoing) and hasClickAction()).performClick()
        assertEquals(1, keeps)
        compose.lastStopEndTrip(endTrip).performClick()
        assertEquals("ended with no second question", 1, ends)
        compose.onNode(isDialog()).assertDoesNotExist()

        show(driving)
        compose.onNode(hasText(endTrip) and hasClickAction()).performClick()
        compose.onNode(isDialog()).assertExists()
        assertEquals(1, ends)
    }

    @Test
    fun itComesUpUnderTheStatusCard_readOut_andMovesNeitherCardNorMap() {
        showTracking()
        compose.waitForIdle()
        val status = bounds(statusLine)
        val padding = mapPadding

        show(arrived)

        assertTrue("under the status card", bounds(title).top > status.bottom)
        compose.onNode(hasText(title)).assert(expectValue(SemanticsProperties.LiveRegion, LiveRegionMode.Polite))
        assertEquals(status, bounds(statusLine))
        assertEquals(padding, mapPadding)
        val least = with(compose.density) { 48.dp.toPx() } - 0.5f
        for (button in listOf(compose.onNode(hasText(keepGoing) and hasClickAction()), compose.lastStopEndTrip(endTrip))) {
            assertTrue("easy to tap", button.fetchSemanticsNode().touchBoundsInRoot.height >= least)
        }
    }

    @Test
    fun itGoesOnceTheDriverHasAnswered_andWhileSignedOut() {
        showTracking()
        for ((why, gone) in listOf(
            "kept going" to arrived.copy(tracking = arrived.tracking.copy(marks = arrived.tracking.marks + TripMark.KEEP_GOING)),
            "ending" to arrived.copy(ending = true),
            "ended" to arrived.copy(activeTrip = null, ended = true),
            "signed out, when no end would reach the server" to
                arrived.copy(tracking = arrived.tracking.copy(problem = TrackingProblem.AUTH_EXPIRED)),
        )) {
            show(arrived)
            assertTrue("before $why", shows(title))
            show(gone)
            assertTrue(why, !shows(title))
        }
    }

    @Test
    fun itsButtonsStayTogether_besideTheTitleOnAPhoneHeldSideways_andNothingIsCutOff() {
        var override by mutableStateOf(DeviceConfigurationOverride.ForcedSize(DpSize(360.dp, 640.dp)))
        compose.setContent {
            DeviceConfigurationOverride(override) {
                AppTheme(darkTheme = false) { LastStopCard(LastStopActions(onEndTrip = {}, onKeepGoing = {})) }
            }
        }
        for (width in listOf(320, 360, 412, 640, 800)) {
            for (direction in LayoutDirection.entries) {
                for (fontScale in listOf(1f, 2f)) {
                    val size = DpSize(width.dp, if (width < 600) 640.dp else 360.dp)
                    compose.runOnIdle {
                        override = DeviceConfigurationOverride.ForcedSize(size) then DeviceConfigurationOverride.FontScale(fontScale) then
                            DeviceConfigurationOverride.LayoutDirection(direction)
                    }
                    compose.waitForIdle()

                    compose.assertNothingIsCutOff()
                    if (fontScale > 1f) continue
                    val shown = "$width dp wide, $direction"
                    assertEquals("$shown: side by side", bounds(keepGoing).center.y, bounds(endTrip).center.y, 1f)
                    val under = bounds(endTrip).top >= bounds(title).bottom
                    assertEquals("$shown: under the title only when upright", width < 600, under)
                }
            }
        }
    }
}
