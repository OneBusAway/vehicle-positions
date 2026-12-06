package org.onebusaway.vehicletracker.ui

import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.v2.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.onebusaway.vehicletracker.R
import org.onebusaway.vehicletracker.ui.routes.RouteBadgeModel
import org.onebusaway.vehicletracker.ui.runs.BoardRun
import org.onebusaway.vehicletracker.ui.runs.RunLabel
import org.onebusaway.vehicletracker.ui.runs.RunPage
import org.onebusaway.vehicletracker.ui.runs.RunsScreenContent
import org.onebusaway.vehicletracker.ui.runs.RunsUiState
import org.onebusaway.vehicletracker.ui.runs.StartRunDialog
import org.onebusaway.vehicletracker.ui.runs.TripRun
import org.onebusaway.vehicletracker.ui.runs.departureBoardsOf
import org.onebusaway.vehicletracker.ui.theme.AppTheme
import java.time.Instant
import java.time.ZoneId
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter

private val pacific = ZoneId.of("America/Los_Angeles")
private fun at(hour: Int, minute: Int): Instant = ZonedDateTime.of(2026, 11, 16, hour, minute, 0, 0, pacific).toInstant()

/**
 * A run frequencies.txt runs has only its pattern's start, so the run board shows No schedule in its place and the
 * start dialog asks with no time; a timetabled run on the same board keeps its time, so the check can see one.
 */
@RunWith(AndroidJUnit4::class)
class FrequentRunBoardTest {
    @get:Rule val compose = createComposeRule()

    private val context = InstrumentationRegistry.getInstrumentation().targetContext
    private val time = DateTimeFormatter.ofPattern("H:mm")

    /** Its pattern starts at 6:05; at 10:00 it would read as long gone. */
    private val frequent = TripRun("F1", "North", 0, "A", "B", at(6, 5), at(6, 45), RunLabel("", ""), fromFrequencies = true)
    private val timetabled = TripRun("T1", "North", 0, "A", "B", at(10, 20), at(11, 0), RunLabel("", ""))

    @Test
    fun aFrequentRunsRow_saysNoSchedule_inPlaceOfItsPatternsStart() {
        val page = RunPage("20261116", pacific, listOf(frequent, timetabled))
        val boards = departureBoardsOf(page, at(10, 0), time)
        compose.setContent {
            AppTheme(darkTheme = false) {
                RunsScreenContent(
                    RunsUiState.Loaded(page, boards.boards, boards.start, null, null),
                    RouteBadgeModel.of("7", "FDB71A", "000000"), "4317", onBack = {}, onBusClick = {}, onRouteClick = {},
                    onRunClick = {}, onReload = {}, onTryAgain = {}, onChangeBus = {}, onChooseAnotherRoute = {},
                    onSessionEnded = {}, account = {},
                )
            }
        }

        compose.onNodeWithText(context.getString(R.string.tracking_adherence_no_schedule)).assertIsDisplayed()
        compose.onAllNodesWithText("6:05", substring = true).assertCountEquals(0)
        compose.onNodeWithText("10:20").assertIsDisplayed()
    }

    @Test
    fun startingAFrequentRun_asksWithNoTime() {
        compose.setContent {
            AppTheme(darkTheme = false) {
                StartRunDialog(
                    run = BoardRun("F1", time = null, headsign = "North", label = RunLabel("", ""), past = false, highlight = null),
                    routeName = "7",
                    vehicleId = "4317",
                    onStart = {},
                    onCancel = {},
                )
            }
        }
        val inDialog = hasAnyAncestor(isDialog())
        // The title's words around its time, "Start the", in the language the test runs in.
        val titleWords = context.getString(R.string.runs_start_title, "\u0000").substringBefore("\u0000").trim()
        require(titleWords.isNotEmpty()) { "the title starts with its time in this language" }

        compose.onNode(hasText(context.getString(R.string.runs_start_message, "7", "North", "4317")) and inDialog).assertIsDisplayed()
        compose.onAllNodes(hasText(titleWords, substring = true) and inDialog).assertCountEquals(0)
    }
}
