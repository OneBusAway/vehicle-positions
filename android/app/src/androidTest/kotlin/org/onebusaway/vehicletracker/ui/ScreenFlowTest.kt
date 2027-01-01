package org.onebusaway.vehicletracker.ui

import android.content.Intent
import android.net.Uri
import android.view.KeyEvent
import androidx.activity.compose.BackHandler
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.requiredWidth
import androidx.compose.foundation.text.input.TextFieldState
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.ProgressBarRangeInfo
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.assert
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsFocused
import androidx.compose.ui.test.assertIsNotFocused
import androidx.compose.ui.test.assertIsNotDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.doubleClick
import androidx.compose.ui.test.getBoundsInRoot
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasContentDescription
import androidx.compose.ui.test.hasScrollToNodeAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.isDisplayed
import androidx.compose.ui.test.isHeading
import androidx.compose.ui.test.isSelectable
import androidx.compose.ui.test.junit4.StateRestorationTester
import androidx.compose.ui.test.junit4.v2.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performImeAction
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.performSemanticsAction
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.navigation.NavHostController
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.rememberNavController
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.onebusaway.vehicletracker.MainActivity
import org.onebusaway.vehicletracker.R
import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.ServerSetupLink
import org.onebusaway.vehicletracker.data.TrackingProblem
import org.onebusaway.vehicletracker.data.TrackingState
import org.onebusaway.vehicletracker.data.TripMark
import org.onebusaway.vehicletracker.data.api.VehicleDto
import org.onebusaway.vehicletracker.engine.AdherenceEvaluator
import org.onebusaway.vehicletracker.engine.AdherenceThresholds
import org.onebusaway.vehicletracker.engine.GeoPoint
import org.onebusaway.vehicletracker.engine.TripGeometry
import org.onebusaway.vehicletracker.engine.TripStop
import org.onebusaway.vehicletracker.service.LocationFix
import org.onebusaway.vehicletracker.ui.components.SPINNER_DELAY_MS
import org.onebusaway.vehicletracker.ui.login.LoginError
import org.onebusaway.vehicletracker.ui.login.LoginField
import org.onebusaway.vehicletracker.ui.login.LoginScreenContent
import org.onebusaway.vehicletracker.ui.login.LoginUiState
import org.onebusaway.vehicletracker.ui.setup.ServerSetupDialog
import org.onebusaway.vehicletracker.ui.permissions.ChecklistRow
import org.onebusaway.vehicletracker.ui.permissions.PermissionRow
import org.onebusaway.vehicletracker.ui.permissions.PreflightContent
import org.onebusaway.vehicletracker.ui.permissions.RowState
import org.onebusaway.vehicletracker.ui.permissions.RowState.ALLOWED
import org.onebusaway.vehicletracker.ui.permissions.RowState.NEEDED
import org.onebusaway.vehicletracker.ui.permissions.RowState.NEEDED_IN_SETTINGS
import org.onebusaway.vehicletracker.ui.permissions.RowState.NEXT
import org.onebusaway.vehicletracker.ui.permissions.RowState.NOT_REACHED
import org.onebusaway.vehicletracker.ui.permissions.RowState.SKIPPED
import org.onebusaway.vehicletracker.ui.resume.ResumeCard
import org.onebusaway.vehicletracker.ui.resume.ResumeShiftScreenContent
import org.onebusaway.vehicletracker.ui.resume.ResumeShiftUiState
import org.onebusaway.vehicletracker.ui.routes.RouteBadgeModel
import org.onebusaway.vehicletracker.ui.routes.RouteItem
import org.onebusaway.vehicletracker.ui.routes.RoutesScreenContent
import org.onebusaway.vehicletracker.ui.routes.RoutesUiState
import org.onebusaway.vehicletracker.ui.runs.Board
import org.onebusaway.vehicletracker.ui.runs.BoardRun
import org.onebusaway.vehicletracker.ui.runs.RunDirection
import org.onebusaway.vehicletracker.ui.runs.RunHighlight
import org.onebusaway.vehicletracker.ui.runs.RunLabel
import org.onebusaway.vehicletracker.ui.runs.RunPage
import org.onebusaway.vehicletracker.ui.runs.RunsScreenContent
import org.onebusaway.vehicletracker.ui.runs.RunsUiState
import org.onebusaway.vehicletracker.ui.runs.TripError
import org.onebusaway.vehicletracker.ui.runs.TripRun
import org.onebusaway.vehicletracker.ui.tracking.StatusArea
import org.onebusaway.vehicletracker.ui.tracking.TrackingScreenContent
import org.onebusaway.vehicletracker.ui.tracking.TrackingUiState
import org.onebusaway.vehicletracker.ui.tracking.TripPanel
import org.onebusaway.vehicletracker.ui.tracking.formatClock
import org.onebusaway.vehicletracker.ui.tracking.statusCardModel
import org.onebusaway.vehicletracker.ui.vehicles.BusGroup
import org.onebusaway.vehicletracker.ui.vehicles.BusSection
import org.onebusaway.vehicletracker.ui.vehicles.BusTile
import org.onebusaway.vehicletracker.ui.vehicles.VehicleScreenContent
import org.onebusaway.vehicletracker.ui.vehicles.VehiclesUiState
import java.time.Instant
import java.time.ZoneId
import java.time.ZonedDateTime
import kotlin.math.absoluteValue

/**
 * Instrumented UI tests that render the stateless screen `Content` composables directly with
 * fake state and no-op callbacks — no Hilt/ViewModel wiring needed. Run with
 * `./gradlew :app:connectedDebugAndroidTest`.
 */
@RunWith(AndroidJUnit4::class)
class ScreenFlowTest {
    @get:Rule val compose = createComposeRule()

    private fun getString(resId: Int): String =
        InstrumentationRegistry.getInstrumentation().targetContext.getString(resId)

    // --- Sign in ---

    private class LoginFields(
        val server: TextFieldState = TextFieldState(),
        val email: TextFieldState = TextFieldState(),
        val password: TextFieldState = TextFieldState(),
    )

    private fun showLogin(
        state: LoginUiState,
        fields: LoginFields = LoginFields(),
        onChangeServer: () -> Unit = {},
        onSignIn: () -> Unit = {},
    ) {
        compose.setContent {
            LoginScreenContent(state, fields.server, fields.email, fields.password, onChangeServer, onEdited = {}, onSignIn = onSignIn)
        }
    }

    // By its label, and whether or not it is enabled: a disabled field has no SetText action.
    private fun loginField(label: Int) =
        compose.onNode(SemanticsMatcher.keyIsDefined(SemanticsProperties.EditableText) and hasText(getString(label)))

    private fun hasError(message: String?) =
        SemanticsMatcher("error is $message") { it.config.getOrNull(SemanticsProperties.Error) == message }

    @Test
    fun loginScreen_saysEachErrorUnderItsFieldAndAnnouncesIt() {
        var state by mutableStateOf(LoginUiState(error = LoginError.MissingField(LoginField.EMAIL)))
        compose.setContent {
            LoginScreenContent(state, TextFieldState(), TextFieldState(), TextFieldState(), {}, {}, {})
        }

        loginField(R.string.login_email_label).assert(hasError(getString(R.string.login_error_missing_email)))
        loginField(R.string.login_server_url_label).assert(hasError(null))
        loginField(R.string.login_password_label).assert(hasError(null))

        state = LoginUiState(error = LoginError.InvalidCredentials)
        loginField(R.string.login_password_label).assert(hasError(getString(R.string.login_error_invalid_credentials)))
        loginField(R.string.login_email_label).assert(hasError(null))

        state = LoginUiState(error = LoginError.Unreachable("https://tracker.example.org/"))
        loginField(R.string.login_server_url_label).assert(hasError(getString(R.string.login_error_check_address)))
        compose.onNode(hasText(resources.getString(R.string.login_error_unreachable, "tracker.example.org")) and announcedPolitely)
            .assertIsDisplayed()

        state = LoginUiState(error = LoginError.InvalidAddress)
        loginField(R.string.login_server_url_label)
            .assert(hasError(getString(R.string.login_error_invalid_address, getString(R.string.login_server_placeholder))))

        state = LoginUiState(error = LoginError.HttpsRequired)
        loginField(R.string.login_server_url_label).assert(hasError(getString(R.string.login_error_https_required, "https://")))

        state = LoginUiState(error = LoginError.NotATrackerServer("https://example.com/"))
        loginField(R.string.login_server_url_label).assert(hasError(getString(R.string.login_error_check_address)))
        compose.onNode(hasText(resources.getString(R.string.login_error_not_tracker, "example.com")) and announcedPolitely)
            .assertIsDisplayed()

        state = LoginUiState(error = LoginError.TooManyAttempts)
        compose.onNode(hasText(getString(R.string.login_error_too_many_tries)) and announcedPolitely).assertIsDisplayed()
        for (field in listOf(R.string.login_server_url_label, R.string.login_email_label, R.string.login_password_label)) {
            loginField(field).assert(hasError(null))
        }

        state = LoginUiState(error = LoginError.ServerError)
        compose.onNodeWithText(getString(R.string.login_error_server)).assertIsDisplayed()
        for (field in listOf(R.string.login_server_url_label, R.string.login_email_label, R.string.login_password_label)) {
            loginField(field).assert(hasError(null))
        }

        state = LoginUiState(error = LoginError.ViewerAccount)
        compose.onNode(hasText(getString(R.string.login_error_viewer)) and announcedPolitely).assertIsDisplayed()
        for (field in listOf(R.string.login_server_url_label, R.string.login_email_label, R.string.login_password_label)) {
            loginField(field).assert(hasError(null))
        }
    }

    @Test
    fun loginScreen_showsAnExampleAddressInTheEmptyServerFieldOnceFocused() {
        showLogin(LoginUiState())
        val server = loginField(R.string.login_server_url_label)
        val example = hasText(getString(R.string.login_server_placeholder))
        require(!example.matches(server.fetchSemanticsNode()))

        server.performClick()

        server.assertIsFocused()
        server.assert(example)
    }

    @Test
    fun loginScreen_changeFocusesTheServerField_anErrorAboutItOnlyOpensIt() {
        var state by mutableStateOf(LoginUiState(savedServer = "https://tracker.example.org/"))
        compose.setContent {
            LoginScreenContent(state, TextFieldState(), TextFieldState(), TextFieldState(), {}, {}, {})
        }
        val server = loginField(R.string.login_server_url_label)

        val aboutTheServer = listOf(
            LoginError.InvalidAddress,
            LoginError.HttpsRequired,
            LoginError.Unreachable("https://tracker.example.org/"),
            LoginError.NotATrackerServer("https://tracker.example.org/"),
        )
        for (error in aboutTheServer) {
            state = LoginUiState(savedServer = state.savedServer, changingServer = true, error = error)
            server.assertIsDisplayed().assertIsNotFocused()
            state = LoginUiState(savedServer = state.savedServer)
            server.assertDoesNotExist()
        }

        state = state.copy(changingServer = true)
        server.assertIsFocused()
    }

    @Test
    fun loginScreen_whileSigningInDisablesTheFieldsAndSaysSo() {
        showLogin(LoginUiState(loading = true))

        compose.onNode(hasText(getString(R.string.login_signing_in)) and announcedPolitely).assertIsNotEnabled()
        compose.onNode(hasText(getString(R.string.login_button)) and hasClickAction()).assertDoesNotExist()
        for (field in listOf(R.string.login_server_url_label, R.string.login_email_label, R.string.login_password_label)) {
            loginField(field).assertIsNotEnabled()
        }
    }

    /** What a field draws, which for a password is not what it holds: TalkBack gets the text, marked as a password. */
    private fun drawnText(node: SemanticsNodeInteraction): String {
        val layouts = mutableListOf<TextLayoutResult>()
        node.performSemanticsAction(SemanticsActions.GetTextLayoutResult) { it(layouts) }
        return layouts.first().layoutInput.text.text
    }

    @Test
    fun loginScreen_eyeShowsAndHidesThePassword() {
        showLogin(LoginUiState(), LoginFields(password = TextFieldState("secret")))
        val password = loginField(R.string.login_password_label)

        assertEquals("\u2022".repeat(6), drawnText(password))
        compose.onNodeWithContentDescription(getString(R.string.login_show_password)).performClick()
        assertEquals("secret", drawnText(password))
        compose.onNodeWithContentDescription(getString(R.string.login_hide_password)).performClick()
        assertEquals("\u2022".repeat(6), drawnText(password))
    }

    @Test
    fun loginScreen_signsInFromTheButtonAndFromTheKeyboard() {
        var signIns = 0
        showLogin(LoginUiState(), onSignIn = { signIns++ })

        compose.onNode(hasText(getString(R.string.login_button)) and hasClickAction()).performClick()
        loginField(R.string.login_password_label).performImeAction()

        assertEquals(2, signIns)
    }

    @Test
    fun loginScreen_showsAKnownServerAsALineUntilChangeIsTapped() {
        var state by mutableStateOf(LoginUiState(savedServer = "https://tracker.example.org/"))
        val server = TextFieldState("https://tracker.example.org/")
        compose.setContent {
            LoginScreenContent(state, server, TextFieldState(), TextFieldState(), { state = state.copy(changingServer = true) }, {}, {})
        }

        compose.onNodeWithText("tracker.example.org").assertIsDisplayed()
        loginField(R.string.login_server_url_label).assertDoesNotExist()

        compose.onNodeWithText(getString(R.string.login_change_server)).performClick()

        loginField(R.string.login_server_url_label).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.login_change_server)).assertDoesNotExist()
    }

    @Test
    fun loginScreen_showsTheAgencysServerAsALineWithNoChange() {
        showLogin(
            LoginUiState(savedServer = "https://saved.example.org/", managedServer = "https://tracker.example.org/"),
            LoginFields(server = TextFieldState("https://tracker.example.org/")),
        )

        compose.onNodeWithText("tracker.example.org").assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.login_server_managed)).assertIsDisplayed()
        compose.onNodeWithText("saved.example.org").assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.login_change_server)).assertDoesNotExist()
        loginField(R.string.login_server_url_label).assertDoesNotExist()
    }

    @Test
    fun loginScreen_saysUnderTheFieldWhenTheAgencysServerCantBeUsed() {
        var state by mutableStateOf(LoginUiState(managedServerInvalid = true))
        compose.setContent {
            LoginScreenContent(state, TextFieldState(), TextFieldState(), TextFieldState(), {}, {}, {})
        }

        loginField(R.string.login_server_url_label).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.login_server_managed_invalid)).assertIsDisplayed()

        // The field's own error takes its place.
        state = state.copy(error = LoginError.MissingField(LoginField.SERVER))
        loginField(R.string.login_server_url_label).assert(hasError(getString(R.string.login_error_missing_server)))
        compose.onNodeWithText(getString(R.string.login_server_managed_invalid)).assertDoesNotExist()
    }

    @Test
    fun loginScreen_signingInAgainShowsTheOpenTripAndAsksOnlyForThePassword() {
        showLogin(
            LoginUiState(
                again = true,
                openTrip = RouteBadgeModel("7", Color(0xFFFDB71A), Color.Black),
                savedEmail = "maria@metro.example",
                savedServer = "https://tracker.example.org/",
            ),
            LoginFields(server = TextFieldState("https://tracker.example.org/"), email = TextFieldState("maria@metro.example")),
        )

        compose.onNodeWithText(getString(R.string.login_trip_open_title)).assertIsDisplayed()
        compose.onNodeWithText(resources.getString(R.string.login_trip_open_message, "7")).assertIsDisplayed()
        compose.onNode(hasText(getString(R.string.login_again_title)) and isHeading()).assertIsDisplayed()
        compose.onNodeWithText(resources.getString(R.string.login_again_subtitle, "maria@metro.example")).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.login_again_button)).assertIsDisplayed()
        compose.onNodeWithText("tracker.example.org").assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.login_change_server)).assertDoesNotExist()
        loginField(R.string.login_password_label).assertIsFocused()
    }

    // --- A setup link ---

    @Test
    fun setupLink_opensTheAppAndNoOtherLinkDoes() {
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        fun activitiesFor(link: String) = context.packageManager.queryIntentActivities(
            Intent(Intent.ACTION_VIEW, Uri.parse(link)).addCategory(Intent.CATEGORY_BROWSABLE).setPackage(context.packageName),
            0,
        ).map { it.activityInfo.name }

        assertEquals(
            listOf(MainActivity::class.java.name),
            activitiesFor("obavehicletracker://setup?server=https%3A%2F%2Ftracker.example.org"),
        )
        assertEquals(emptyList<String>(), activitiesFor("obavehicletracker://other?server=https%3A%2F%2Ftracker.example.org"))
        assertEquals(emptyList<String>(), activitiesFor("https://setup?server=https%3A%2F%2Ftracker.example.org"))
    }

    @Test
    fun setupDialog_asksNamingTheHostThenSaysWhyALinkWasNotUsed() {
        var decision by mutableStateOf<ServerSetupLink.Decision>(
            ServerSetupLink.Decision.Confirm("https://tracker.example.org/", "tracker.example.org"),
        )
        var confirmed: String? = null
        var dismissals = 0
        compose.setContent { ServerSetupDialog(decision, onConfirm = { confirmed = it }, onDismiss = { dismissals++ }) }

        compose.onNodeWithText(resources.getString(R.string.server_setup_confirm_title, "tracker.example.org")).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.server_setup_confirm_message)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.server_setup_ok)).assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.server_setup_cancel)).performClick()
        assertEquals(1, dismissals)
        compose.onNodeWithText(getString(R.string.server_setup_use)).performClick()
        assertEquals("https://tracker.example.org/", confirmed)

        val refusals = listOf(
            ServerSetupLink.Decision.RefusedSignedIn("positions.example.org") to
                resources.getString(R.string.server_setup_refused_signed_in, "positions.example.org"),
            ServerSetupLink.Decision.RefusedSignedIn(host = null) to getString(R.string.server_setup_refused_trip_open),
            ServerSetupLink.Decision.RefusedManaged to getString(R.string.server_setup_refused_managed),
            ServerSetupLink.Decision.Invalid to getString(R.string.server_setup_invalid),
        )
        for ((refusal, words) in refusals) {
            decision = refusal
            compose.onNodeWithText(words).assertIsDisplayed()
            compose.onNodeWithText(getString(R.string.server_setup_use)).assertDoesNotExist()
            compose.onNodeWithText(getString(R.string.server_setup_cancel)).assertDoesNotExist()
            compose.onNodeWithText(getString(R.string.server_setup_ok)).performClick()
        }
        assertEquals(5, dismissals)
        assertEquals("only the first could be agreed to", "https://tracker.example.org/", confirmed)
    }

    @Test
    fun loginScreen_titleIsAHeading() {
        showLogin(LoginUiState())

        compose.onNode(hasText(getString(R.string.login_title)) and isHeading()).assertIsDisplayed()
    }

    @Test
    fun loginScreen_scrollsToSignInAtALargeFontScale() {
        compose.setContent {
            CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, fontScale = 2f)) {
                // A short screen, so Sign in starts below the fold whatever the test device.
                Box(Modifier.height(360.dp)) {
                    LoginScreenContent(LoginUiState(), TextFieldState(), TextFieldState(), TextFieldState(), {}, {}, {})
                }
            }
        }

        val signIn = compose.onNode(hasText(getString(R.string.login_button)) and hasClickAction())
        signIn.assertIsNotDisplayed()
        signIn.performScrollTo().assertIsDisplayed()
    }

    // --- The checklist before a trip ---

    private fun checklist(vararg states: RowState) = PermissionRow.entries.zip(states.toList()) { row, state -> ChecklistRow(row, state) }

    private fun showChecklist(
        rows: List<ChecklistRow>,
        canContinue: Boolean = true,
        onBack: () -> Unit = {},
        onContinue: () -> Unit = {},
        onRowAction: () -> Unit = {},
    ) {
        compose.setContent { PreflightContent("4317", rows, canContinue, onBack, onContinue, onRowAction) }
    }

    /** The end of a row as TalkBack reads it: the row's name, then its state. */
    private fun rowSays(title: Int, state: Int) =
        hasContentDescription(resources.getString(R.string.preflight_row_state, getString(title), getString(state)))

    @Test
    fun preflight_saysEachRowsStateInWords() {
        showChecklist(checklist(ALLOWED, ALLOWED, ALLOWED, SKIPPED, NEXT, NOT_REACHED))

        compose.onNode(hasText(getString(R.string.preflight_title)) and isHeading()).assertIsDisplayed()
        compose.onNodeWithText(resources.getString(R.string.preflight_message, "4317")).assertIsDisplayed()
        for (title in listOf(R.string.preflight_location, R.string.preflight_precise, R.string.preflight_background)) {
            compose.onNode(rowSays(title, R.string.preflight_allowed) and announcedPolitely).assertIsDisplayed()
        }
        compose.onNode(rowSays(R.string.preflight_notifications, R.string.preflight_skipped) and announcedPolitely).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.preflight_skipped_why)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.preflight_notifications_why)).assertDoesNotExist()
        compose.onNode(rowSays(R.string.preflight_battery, R.string.preflight_next) and announcedPolitely).performScrollTo().assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.preflight_battery_why)).performScrollTo().assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.preflight_location_services_why)).performScrollTo().assertIsDisplayed()
    }

    @Test
    fun preflight_continueWalksTheStepsAndWaitsWhileAndroidAsks() {
        var continued = 0
        var canContinue by mutableStateOf(true)
        compose.setContent {
            PreflightContent("4317", checklist(NEXT, NOT_REACHED, NOT_REACHED, NOT_REACHED, NOT_REACHED, NOT_REACHED), canContinue, {}, { continued++ }, {})
        }

        compose.onNodeWithText(getString(R.string.preflight_continue)).performClick()
        assertEquals(1, continued)
        canContinue = false
        compose.onNodeWithText(getString(R.string.preflight_continue)).assertIsNotEnabled()
    }

    @Test
    fun preflight_offersTryAgainOrOpenSettingsWhenLocationIsRefused() {
        var actions = 0
        var rows by mutableStateOf(checklist(NEEDED, NOT_REACHED, NOT_REACHED, NOT_REACHED, NOT_REACHED, NOT_REACHED))
        compose.setContent { PreflightContent("4317", rows, false, {}, {}, { actions++ }) }

        compose.onNodeWithText(getString(R.string.preflight_location_needed)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.preflight_open_settings)).assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.preflight_try_again)).performClick()

        rows = checklist(NEEDED_IN_SETTINGS, NOT_REACHED, NOT_REACHED, NOT_REACHED, NOT_REACHED, NOT_REACHED)
        compose.onNodeWithText(getString(R.string.preflight_try_again)).assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.preflight_open_settings)).performClick()

        assertEquals(2, actions)
    }

    @Test
    fun preflight_backLeavesTheChecklist() {
        var back = false
        showChecklist(checklist(NEXT, NOT_REACHED, NOT_REACHED, NOT_REACHED, NOT_REACHED, NOT_REACHED), onBack = { back = true })

        compose.onNodeWithContentDescription(getString(R.string.setup_navigate_up)).performClick()

        assertTrue(back)
    }

    @Test
    fun trackingScreen_showsNoProblemLineWhileAllIsWell() {
        showTracking(TrackingState(active = true, problem = TrackingProblem.NONE, geometry = t1))

        for (title in listOf(R.string.tracking_problem_no_network, R.string.tracking_problem_no_gps, R.string.tracking_problem_clock_skew)) {
            compose.onNodeWithText(getString(title)).assertDoesNotExist()
        }
        compose.onNodeWithText(getString(R.string.tracking_signed_out_title)).assertDoesNotExist()
    }

    // --- Resume ---

    private val resumeTrip = ActiveTrip(7L, "T1", "4317", "100263", "20260902", 100L)
    private val runAt: Instant = ZonedDateTime.of(2026, 9, 2, 6, 58, 0, 0, ZoneId.of("America/Los_Angeles")).toInstant()
    private val resumeCard = ResumeCard(
        route = RouteBadgeModel("7", Color(0xFFFDB71A), Color.Black),
        headsign = "Downtown Seattle Via Rainier Ave S",
        runStartsAt = runAt,
        vehicleId = "4317",
        startedAt = runAt,
        zone = ZoneId.of("America/Los_Angeles"),
    )

    private class ResumeCalls(var resumed: Int = 0, var ended: Int = 0, var endedLocally: Int = 0, var keptTrip: Int = 0)

    private fun showResume(state: ResumeShiftUiState, now: () -> Long = { runAt.epochSecond + 23 * 60 }): ResumeCalls {
        val calls = ResumeCalls()
        compose.setContent {
            ResumeShiftScreenContent(state, now, { calls.resumed++ }, { calls.ended++ }, { calls.endedLocally++ }, { calls.keptTrip++ })
        }
        return calls
    }

    @Test
    fun resumeScreen_showsTheTripAsTheDriverKnowsItAndOffersBothActions() {
        val calls = showResume(ResumeShiftUiState(trip = resumeTrip, card = resumeCard))
        val at = formatClock(runAt, resumeCard.zone, resources.configuration.locales[0])

        compose.onNode(hasText(getString(R.string.resume_title)) and isHeading()).assertIsDisplayed()
        compose.onNodeWithText("7").assertIsDisplayed()
        compose.onNodeWithText("Downtown Seattle Via Rainier Ave S").assertIsDisplayed()
        compose.onNodeWithText(resources.getString(R.string.resume_run, at)).assertIsDisplayed()
        compose.onNodeWithText(resources.getString(R.string.resume_bus, "4317")).assertIsDisplayed()
        compose.onNodeWithText(resources.getQuantityString(R.plurals.resume_started_minutes_ago, 23, 23, at)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.resume_button)).performClick()
        compose.onNodeWithText(getString(R.string.resume_end_trip_button)).performClick()
        assertEquals(1, calls.resumed)
        assertEquals(1, calls.ended)
    }

    @Test
    fun resumeScreen_namesATripWithNoScheduleByItsRoute() {
        showResume(ResumeShiftUiState(trip = resumeTrip, card = resumeCard.copy(route = RouteBadgeModel("100263", null, null), headsign = null, runStartsAt = null)))

        compose.onNodeWithText(resources.getString(R.string.resume_route, "100263")).assertIsDisplayed()
        compose.onNodeWithText(resources.getString(R.string.resume_run, formatClock(runAt, resumeCard.zone, resources.configuration.locales[0]))).assertDoesNotExist()
    }

    @Test
    fun resumeScreen_ticksTheStartedTimeOnceAMinute() {
        var now = runAt.epochSecond + 23 * 60 + 30
        compose.mainClock.autoAdvance = false
        showResume(ResumeShiftUiState(trip = resumeTrip, card = resumeCard), now = { now })
        val at = formatClock(runAt, resumeCard.zone, resources.configuration.locales[0])
        compose.onNodeWithText(resources.getQuantityString(R.plurals.resume_started_minutes_ago, 23, 23, at)).assertIsDisplayed()

        now += 30
        compose.mainClock.advanceTimeBy(30_000)
        compose.mainClock.advanceTimeByFrame()

        compose.onNodeWithText(resources.getQuantityString(R.plurals.resume_started_minutes_ago, 24, 24, at)).assertIsDisplayed()
    }

    @Test
    fun resumeScreen_disablesBothActionsAndSaysSoWhileTheTripLoads() {
        compose.mainClock.autoAdvance = false
        showResume(ResumeShiftUiState())

        compose.onNodeWithText(getString(R.string.resume_button)).assertIsNotEnabled()
        compose.onNodeWithText(getString(R.string.resume_end_trip_button)).assertIsNotEnabled()
        // A quick read goes straight to the card; only a slow one says it is loading.
        compose.mainClock.advanceTimeBy(SPINNER_DELAY_MS - 100)
        compose.onNodeWithText(getString(R.string.resume_loading)).assertDoesNotExist()
        compose.mainClock.advanceTimeBy(200)
        compose.onNodeWithText(getString(R.string.resume_loading)).assertIsDisplayed()
    }

    @Test
    fun resumeScreen_saysEndingTripAndWaits() {
        showResume(ResumeShiftUiState(trip = resumeTrip, card = resumeCard, ending = true))

        compose.onNodeWithText(getString(R.string.resume_ending)).assertIsNotEnabled()
        compose.onNodeWithText(getString(R.string.resume_button)).assertIsNotEnabled()
    }

    @Test
    fun resumeScreen_saysAFailedEndAboveTryAgainAndEndOnThisPhone() {
        val calls = showResume(ResumeShiftUiState(trip = resumeTrip, card = resumeCard, endTripError = true))

        compose.onNode(hasText(getString(R.string.resume_end_failed)) and announcedPolitely).assertIsDisplayed()
        compose.onNode(isDialog()).assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.resume_button)).assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.tracking_end_trip_error_retry)).performScrollTo().performClick()
        compose.onNodeWithText(getString(R.string.tracking_end_trip_error_end_locally)).performScrollTo().performClick()
        assertEquals(1, calls.ended)
        assertEquals(1, calls.endedLocally)
    }

    @Test
    fun resumeScreen_goesBackFromAFailedEndByItsButtonOrBack() {
        val calls = showResume(ResumeShiftUiState(trip = resumeTrip, card = resumeCard, endTripError = true))

        compose.onNodeWithText(getString(R.string.resume_end_failed_back)).performScrollTo().performClick()
        assertEquals(1, calls.keptTrip)
        InstrumentationRegistry.getInstrumentation().sendKeyDownUpSync(KeyEvent.KEYCODE_BACK)
        compose.waitForIdle()
        assertEquals(2, calls.keptTrip)
    }

    @Test
    fun resumeScreen_hasNoWayBackBeforeAnEndFails() {
        showResume(ResumeShiftUiState(trip = resumeTrip, card = resumeCard))

        compose.onNodeWithText(getString(R.string.resume_end_failed_back)).assertDoesNotExist()
    }

    @Test
    fun resumeScreen_scrollsToEndTripAtALargeFontScale() {
        compose.setContent {
            CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, fontScale = 2f)) {
                // A short screen, so End trip starts below the fold whatever the test device.
                Box(Modifier.height(360.dp)) {
                    ResumeShiftScreenContent(ResumeShiftUiState(trip = resumeTrip, card = resumeCard), { runAt.epochSecond }, {}, {}, {}, {})
                }
            }
        }

        val endTrip = compose.onNodeWithText(getString(R.string.resume_end_trip_button))
        endTrip.assertIsNotDisplayed()
        endTrip.performScrollTo().assertIsDisplayed()
    }

    // --- The status card, against the server fixture's trip T1 ---

    private val resources get() = InstrumentationRegistry.getInstrumentation().targetContext.resources
    private val pacific = ZoneId.of("America/Los_Angeles")

    private fun at(hour: Int, minute: Int): Instant = ZonedDateTime.of(2026, 9, 2, hour, minute, 0, 0, pacific).toInstant()

    /** A straight 1 km run north with stops at 0, 500 and 1001 m, scheduled 08:00, 08:05, 08:10. */
    private val t1 = TripGeometry(
        tripId = "T1",
        serviceDate = "20260902",
        timezone = pacific,
        shapePoints = listOf(GeoPoint(47.6000, -122.3300), GeoPoint(47.6045, -122.3300), GeoPoint(47.6090, -122.3300)),
        stops = listOf(
            TripStop("ST1", "Stop ST1", 47.6000, -122.3300, 0.0, at(8, 0), at(8, 0)),
            TripStop("ST2", "Stop ST2", 47.6045, -122.3300, 500.0, at(8, 5), at(8, 5)),
            TripStop("ST3", "Stop ST3", 47.6090, -122.3300, 1001.0, at(8, 10), at(8, 10)),
        ),
        thresholds = AdherenceThresholds(maxShapeDistanceM = 60.0, scheduleEarlyS = 900, scheduleLateS = 5400),
    )

    private fun judged(lat: Double, lon: Double, time: Instant) = requireNotNull(AdherenceEvaluator.of(t1)).evaluate(
        LocationFix(lat, lon, bearing = 0.0, speed = 8.0, accuracy = 5.0, timeEpochSec = time.epochSecond),
        previous = null,
    )

    private fun showTracking(tracking: TrackingState, activeTrip: ActiveTrip? = null, onReauthClick: () -> Unit = {}) {
        compose.setContent {
            TrackingScreenContent(
                state = TrackingUiState(tracking = tracking, activeTrip = activeTrip),
                onEndTripClick = {},
                onEndTripLocallyClick = {},
                onDismissError = {},
                onReauthClick = onReauthClick,
            )
        }
    }

    private val announcedPolitely = SemanticsMatcher.expectValue(SemanticsProperties.LiveRegion, LiveRegionMode.Polite)

    /** The status card's answer: the one text on the screen that TalkBack announces as it changes. */
    private fun answer(text: String) = compose.onNode(hasText(text) and announcedPolitely)

    /**
     * The one node showing [text] on the screen. The trip panel repeats some of the card's words,
     * and is laid out below the screen while it is down.
     */
    private fun shown(text: String, substring: Boolean = false): SemanticsNodeInteraction {
        val nodes = compose.onAllNodesWithText(text, substring = substring)
        val onScreen = nodes.fetchSemanticsNodes().indices.filter { nodes[it].isDisplayed() }
        assertEquals("nodes showing '$text'", 1, onScreen.size)
        return nodes[onScreen.single()]
    }

    @Test
    fun trackingScreen_showsAdherenceAndTheNextStop() {
        showTracking(TrackingState(active = true, geometry = t1, adherence = judged(47.6045, -122.3300, at(8, 5))))

        answer(getString(R.string.tracking_adherence_on_time)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_adherence_next_stop)).assertIsDisplayed()
        shown("Stop ST3")
        // ~501 m to ST3, due at 08:10 on the agency's clock whatever the device's zone.
        compose.onNodeWithText(resources.getString(R.string.tracking_adherence_distance_m, 501), substring = true).assertIsDisplayed()
        shown("8:10", substring = true)
    }

    @Test
    fun trackingScreen_countsTheTripTimeFromItsStart() {
        val startedAt = System.currentTimeMillis() / 1000 - 65
        showTracking(TrackingState(active = true, tripStartedAtEpochSec = startedAt, geometry = t1))

        // 01:05, or a second or two more on a slow device.
        compose.onNodeWithText("01:0", substring = true).assertIsDisplayed()
    }

    @Test
    fun trackingScreen_showsTheNextStopInKilometresPastOneKilometre() {
        // Without ST2, the next stop from ST1 is ST3, 1001 m on.
        val twoStops = t1.copy(stops = listOf(t1.stops[0], t1.stops[2]))
        val adherence = requireNotNull(AdherenceEvaluator.of(twoStops)).evaluate(
            LocationFix(47.6000, -122.3300, bearing = 0.0, speed = 8.0, accuracy = 5.0, timeEpochSec = at(8, 0).epochSecond),
            previous = null,
        )
        showTracking(TrackingState(active = true, geometry = twoStops, adherence = adherence))

        compose.onNodeWithText(resources.getString(R.string.tracking_adherence_distance_km, 1.0), substring = true).assertIsDisplayed()
    }

    @Test
    fun trackingScreen_showsWholeMinutesLate() {
        // 400 s behind ST2's schedule rounds to 7 minutes.
        showTracking(TrackingState(active = true, geometry = t1, adherence = judged(47.6045, -122.3300, at(8, 5).plusSeconds(400))))

        answer(resources.getQuantityString(R.plurals.tracking_adherence_minutes_late, 7, 7)).assertIsDisplayed()
    }

    @Test
    fun trackingScreen_showsOffScheduleWithTheDeviation() {
        showTracking(TrackingState(active = true, geometry = t1, adherence = judged(47.6000, -122.3300, at(8, 0).plusSeconds(6000))))

        answer(resources.getQuantityString(R.plurals.tracking_adherence_minutes_late, 100, 100)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_adherence_off_schedule)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_adherence_right_run)).assertIsDisplayed()
        shown("Next Stop ST2", substring = true)
    }

    @Test
    fun trackingScreen_showsOffRouteButAnnouncesItWithoutTheDistance() {
        // 0.017° of longitude east of the line is ~1.28 km.
        showTracking(TrackingState(active = true, geometry = t1, adherence = judged(47.6045, -122.3130, at(8, 5))))

        answer(getString(R.string.tracking_adherence_off_route_short)).assertIsDisplayed()
        // Drawn on the card, but changing with every fix, so TalkBack is never handed it to read out.
        val distance = resources.getString(R.string.tracking_adherence_distance_km, 1.3)
        compose.onNodeWithText(resources.getString(R.string.tracking_adherence_off_route, distance)).assertDoesNotExist()
        shown("Stop ST3")
    }

    @Test
    fun trackingScreen_waitsForTheFirstFixFromTheFirstStop() {
        showTracking(TrackingState(active = true, geometry = t1), activeTrip = ActiveTrip(7L, "T1", "4317", "R1", "20260902", 100L))

        compose.onNodeWithText(getString(R.string.tracking_adherence_waiting_for_gps)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_adherence_from)).assertIsDisplayed()
        shown("Stop ST1")
        // "8:00 AM run · 4317", with the time in whatever style the device's locale writes it.
        compose.onNodeWithText(resources.getString(R.string.tracking_adherence_run_vehicle, "", "4317"), substring = true).assertIsDisplayed()
    }

    @Test
    fun trackingScreen_saysWhenThereIsNoScheduleToJudgeAgainst() {
        showTracking(TrackingState(active = true, geometry = null))

        compose.onNodeWithText(getString(R.string.tracking_adherence_no_schedule)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_adherence_no_schedule_riders)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_adherence_no_schedule_detail)).assertIsDisplayed()
    }

        @Test
    fun trackingScreen_noScheduleWithNoConnection_omitsRidersSeeYou() {
        showTracking(TrackingState(active = true, geometry = null, problem = TrackingProblem.NO_NETWORK))

        compose.onNodeWithText(getString(R.string.tracking_adherence_no_schedule)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_adherence_no_schedule_riders)).assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.tracking_adherence_no_schedule_detail)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_problem_no_network)).assertIsDisplayed()
    }

    @Test
    fun trackingScreen_noScheduleWithServerError_omitsRidersSeeYou() {
        showTracking(TrackingState(active = true, geometry = null, problem = TrackingProblem.SERVER_ERROR))

        compose.onNodeWithText(getString(R.string.tracking_adherence_no_schedule)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_adherence_no_schedule_riders)).assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.tracking_adherence_no_schedule_detail)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_problem_server_error)).assertIsDisplayed()
    }

    @Test
    fun trackingScreen_tellsTheMapHowMuchTheCardAndTripBarCover() {
        var covered: PaddingValues? = null
        compose.setContent {
            TrackingScreenContent(
                state = TrackingUiState(tracking = TrackingState(active = true, geometry = t1, adherence = judged(47.6045, -122.3300, at(8, 5)))),
                onEndTripClick = {},
                onEndTripLocallyClick = {},
                onDismissError = {},
                onReauthClick = {},
                map = { modifier, contentPadding, _ ->
                    covered = contentPadding
                    Spacer(modifier)
                },
            )
        }
        compose.waitForIdle()

        val padding = requireNotNull(covered)
        val screenBottom = compose.onRoot().getBoundsInRoot().bottom
        // The uncovered map starts within the card's bottom padding, under its last line, and ends
        // where the trip bar's drag handle begins.
        val cardLastLine = shown("8:10", substring = true).getBoundsInRoot().bottom
        assertTrue(padding.calculateTopPadding() - cardLastLine in 0.dp..20.dp)
        val sheetTop = compose.onNode(SemanticsMatcher.keyIsDefined(SemanticsActions.Expand)).getBoundsInRoot().top
        assertTrue((sheetTop - (screenBottom - padding.calculateBottomPadding())).value.absoluteValue <= 1f)
    }

    // --- The trip bar, and the panel it pulls up into ---

    private val route7 = t1.copy(routeShortName = "7", routeColor = "FDB71A", routeTextColor = "000000", headsign = "Downtown Seattle")
    private val trip4317 = ActiveTrip(7L, "T1", "4317", "R1", "20260902", 100L)
    private val onTheRoad = TrackingState(active = true, fixesSent = 142, geometry = route7, adherence = judged(47.6030, -122.3300, at(8, 5)))
    private val panelHandle get() = compose.onNode(SemanticsMatcher.keyIsDefined(SemanticsActions.Expand))

    @Test
    fun tripBar_showsTheRouteWhereItIsHeadedAndWhatWasSent() {
        showTracking(onTheRoad, activeTrip = trip4317)

        compose.onNodeWithText("7").assertIsDisplayed()
        compose.onNodeWithText("Downtown Seattle", substring = true).assertIsDisplayed()
        compose.onNodeWithText(resources.getQuantityString(R.plurals.tracking_bar_sent, 142, 142), substring = true).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_end_trip_button)).assertIsDisplayed()
    }

    @Test
    fun tripBar_saysEndingOnTheButtonWhileTheEndIsOnItsWay() {
        compose.setContent {
            TrackingScreenContent(
                state = TrackingUiState(tracking = onTheRoad, activeTrip = trip4317, ending = true),
                onEndTripClick = {},
                onEndTripLocallyClick = {},
                onDismissError = {},
                onReauthClick = {},
            )
        }

        compose.onNodeWithText(getString(R.string.tracking_end_trip_ending)).assertIsDisplayed().assertIsNotEnabled()
        compose.onNodeWithText(getString(R.string.tracking_end_trip_button)).assertDoesNotExist()
    }

    private fun showTripBar(width: Dp, geometry: TripGeometry) {
        val twentyMinutesIn = onTheRoad.copy(geometry = geometry, tripStartedAtEpochSec = System.currentTimeMillis() / 1000 - 1188)
        compose.setContent {
            // Required, not preferred: CI's emulator is only 320 dp wide, and would squeeze a preferred width.
            Box(Modifier.requiredWidth(width)) {
                TrackingScreenContent(
                    state = TrackingUiState(tracking = twentyMinutesIn, activeTrip = trip4317),
                    onEndTripClick = {},
                    onEndTripLocallyClick = {},
                    onDismissError = {},
                    onReauthClick = {},
                )
            }
        }
    }

    private fun assertSentCountWhole() {
        val sent = resources.getQuantityString(R.plurals.tracking_bar_sent, 142, 142)
        // The bar is one button to TalkBack, so its texts are found in the unmerged tree.
        val layouts = mutableListOf<TextLayoutResult>()
        compose.onNodeWithText(sent, useUnmergedTree = true).fetchSemanticsNode()
            .config[SemanticsActions.GetTextLayoutResult].action?.invoke(layouts)
        // Squeezed, the text wraps after the number and its one line shows only that.
        val layout = layouts.single()
        assertEquals(sent, sent.substring(0, layout.getLineEnd(0, visibleEnd = true)))
    }

    @Test
    fun tripBar_keepsTheSentCountWholeOnA360dpPhone() {
        showTripBar(360.dp, route7)

        assertSentCountWhole()
    }

    @Test
    fun tripBar_keepsTheSentCountWholeBesideALongRouteName() {
        // A Pixel 5, where "7" leaves room to spare and RapidRide's "E Line" does not.
        showTripBar(393.dp, route7.copy(routeShortName = "E Line"))

        assertSentCountWhole()
    }

    // --- Ending the trip ---

    private fun showEnding(state: TrackingUiState, onEnd: () -> Unit = {}, onEndLocally: () -> Unit = {}) {
        compose.setContent {
            TrackingScreenContent(
                state = state,
                onEndTripClick = onEnd,
                onEndTripLocallyClick = onEndLocally,
                onDismissError = {},
                onReauthClick = {},
            )
        }
    }

    private fun inDialog(text: String) = compose.onNode(hasText(text) and hasAnyAncestor(isDialog()))

    @Test
    fun endTrip_asksFirstAndKeepGoingKeepsTheTrip() {
        var ended = false
        showEnding(TrackingUiState(tracking = onTheRoad, activeTrip = trip4317), onEnd = { ended = true })

        compose.onNodeWithText(getString(R.string.tracking_end_trip_button)).performClick()

        compose.onNodeWithText(getString(R.string.tracking_end_trip_dialog_title)).assertIsDisplayed()
        // "Reports stop, and route 7's 8:00 AM run is marked complete. 142 reports were sent.",
        // with the time in the device's style.
        val message = resources.getQuantityString(R.plurals.tracking_end_trip_dialog_message, 142, "7", "8:00", 142)
        compose.onNodeWithText(message.substringBefore("8:00"), substring = true).assertIsDisplayed()
        compose.onNodeWithText(message.substringAfter("8:00"), substring = true).assertIsDisplayed()

        inDialog(getString(R.string.tracking_end_trip_dialog_cancel)).performClick()

        compose.onNodeWithText(getString(R.string.tracking_end_trip_dialog_title)).assertDoesNotExist()
        assertFalse(ended)
    }

    @Test
    fun endTrip_endsTheTripOnceConfirmed() {
        var ended = false
        showEnding(TrackingUiState(tracking = onTheRoad, activeTrip = trip4317), onEnd = { ended = true })

        compose.onNodeWithText(getString(R.string.tracking_end_trip_button)).performClick()
        inDialog(getString(R.string.tracking_end_trip_dialog_confirm)).performClick()

        assertTrue(ended)
        compose.onNodeWithText(getString(R.string.tracking_end_trip_dialog_title)).assertDoesNotExist()
    }

    @Test
    fun endTrip_saysThisRunWhenThePhoneHasNoRouteForIt() {
        showEnding(TrackingUiState(tracking = TrackingState(active = true, fixesSent = 1, geometry = null)))

        compose.onNodeWithText(getString(R.string.tracking_end_trip_button)).performClick()

        compose.onNodeWithText(resources.getQuantityString(R.plurals.tracking_end_trip_dialog_message_no_run, 1, 1)).assertIsDisplayed()
    }

    @Test
    fun endTrip_saysThisRunForARouteTheFeedGaveNoName() {
        showEnding(TrackingUiState(tracking = onTheRoad.copy(geometry = route7.copy(routeShortName = ""))))

        compose.onNodeWithText(getString(R.string.tracking_end_trip_button)).performClick()

        compose.onNodeWithText(resources.getQuantityString(R.plurals.tracking_end_trip_dialog_message_no_run, 142, 142)).assertIsDisplayed()
    }

    @Test
    fun endTrip_thatFailedOffersToTryAgainOrEndOnThisPhone() {
        var retried = false
        var endedHere = false
        showEnding(
            TrackingUiState(tracking = onTheRoad, activeTrip = trip4317, endTripError = true),
            onEnd = { retried = true },
            onEndLocally = { endedHere = true },
        )

        compose.onNodeWithText(getString(R.string.tracking_end_trip_error_title)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_end_trip_error_message)).assertIsDisplayed()
        inDialog(getString(R.string.tracking_end_trip_error_retry)).performClick()
        assertTrue(retried)
        inDialog(getString(R.string.tracking_end_trip_error_end_locally)).performClick()
        assertTrue(endedHere)
    }

    @Test
    fun tripPanel_opensFromItsDragHandleWithTheRunReportsAndStops() {
        showTracking(onTheRoad, activeTrip = trip4317)
        compose.onNodeWithText(getString(R.string.tracking_fact_run)).assertIsNotDisplayed()

        panelHandle.performSemanticsAction(SemanticsActions.Expand)

        compose.onNodeWithText(getString(R.string.tracking_fact_run)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_reports_reporting)).assertIsDisplayed()
        // The vehicle between ST1, which it has passed, and ST2, which is next: rows of a stop's
        // name and time, and of the vehicle and how it is keeping to the schedule.
        fun row(first: String, second: String) = compose.onNode(hasText(first) and hasText(second, substring = true))
        row("Stop ST1", "8:00").assertIsDisplayed()
        // 100 s behind ST1 to ST2's schedule, which is on time and reads as 2 min late.
        row("4317", resources.getQuantityString(R.plurals.tracking_adherence_minutes_late, 2, 2)).assertIsDisplayed()
        // The card above says On time: inside the window, the minutes are the row's alone.
        answer(getString(R.string.tracking_adherence_on_time)).assertIsDisplayed()
        row("Stop ST2", "8:05").assertIsDisplayed()
        // Under the occupancy row, a 640 dp screen leaves the end of the line just past the panel's
        // edge: the stops scroll, as a real run's always do.
        val endOfTheLine = hasText("Stop ST3") and hasText("8:10", substring = true)
        compose.onNode(hasScrollToNodeAction()).performScrollToNode(endOfTheLine)
        compose.onNode(endOfTheLine).assertIsDisplayed()
    }

    @Test
    fun tripPanel_foldsThePassedStopsAboveTheLastOneUntilTapped() {
        // Heading for ST3: ST2 is the stop last passed, and ST1 above it folds into one row.
        showTracking(onTheRoad.copy(adherence = judged(47.6060, -122.3300, at(8, 7))), activeTrip = trip4317)
        panelHandle.performSemanticsAction(SemanticsActions.Expand)

        val folded = compose.onNodeWithText(resources.getQuantityString(R.plurals.tracking_stops_passed, 1, 1))
        folded.assertIsDisplayed()
        folded.assert(SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, getString(R.string.tracking_stops_passed_collapsed)))
        compose.onNodeWithText("Stop ST1").assertDoesNotExist()

        folded.performClick()

        compose.onNode(hasText("Stop ST1") and hasText("8:00", substring = true)).assertIsDisplayed()
        folded.assert(SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, getString(R.string.tracking_stops_passed_expanded)))
    }

    @Test
    fun tripPanel_opensWhenTheBarIsTapped() {
        showTracking(onTheRoad, activeTrip = trip4317)
        val bar = compose.onNodeWithText("Downtown Seattle", substring = true)
        val clickLabel = getString(R.string.tracking_bar_click_label)
        bar.assert(SemanticsMatcher("click label is $clickLabel") { it.config.getOrNull(SemanticsActions.OnClick)?.label == clickLabel })

        bar.performClick()

        compose.onNodeWithText(getString(R.string.tracking_fact_run)).assertIsDisplayed()
    }

    @Test
    fun tripPanel_holdsItsRowsBelowTheScreenWhileDown() {
        // Under a navigation bar (Android 15 and later draw the panel beneath it) the rows below the
        // bar would otherwise sit on screen, faded, while the panel is down.
        val navigationBar = 48.dp
        var shown by mutableStateOf(0f)
        compose.setContent {
            TripPanel(
                state = TrackingUiState(tracking = onTheRoad, activeTrip = trip4317),
                model = statusCardModel(onTheRoad, vehicleId = "4317"),
                onEndTripClick = {},
                onBarClick = {},
                onOccupancyClick = {},
                onBarHeightChanged = {},
                rowsAlpha = { shown },
                navigationBarPx = with(LocalDensity.current) { navigationBar.roundToPx() },
            )
        }
        val run = compose.onNodeWithText(getString(R.string.tracking_fact_run))
        val heldTop = run.getBoundsInRoot().top

        shown = 1f
        compose.waitForIdle()

        assertEquals(navigationBar.value, (heldTop - run.getBoundsInRoot().top).value, 0.5f)
    }

    @Test
    fun tripPanel_stopsBelowTheProblemLineAndTheSignedOutCard() {
        // A run with the stops of a real one, so the panel reaches its limit when pulled up.
        val longRun = t1.copy(
            stops = List(40) { i -> TripStop("S$i", "Stop $i", 47.6000 + i * 0.0001, -122.3300, i * 25.0, at(8, i), at(8, i)) },
        )
        var problem by mutableStateOf(TrackingProblem.NO_NETWORK)
        compose.setContent {
            TrackingScreenContent(
                state = TrackingUiState(tracking = onTheRoad.copy(geometry = longRun, problem = problem), activeTrip = trip4317),
                onEndTripClick = {},
                onEndTripLocallyClick = {},
                onDismissError = {},
                onReauthClick = {},
            )
        }
        panelHandle.performSemanticsAction(SemanticsActions.Expand)
        compose.waitForIdle()

        // Open, the handle offers Collapse instead of Expand.
        val openHandle = compose.onNode(SemanticsMatcher.keyIsDefined(SemanticsActions.Collapse))
        fun assertHandleBelow(text: String) {
            val handleTop = openHandle.getBoundsInRoot().top
            val bottom = compose.onNodeWithText(text).getBoundsInRoot().bottom
            assertTrue("the panel's handle ($handleTop) is under '$text' ($bottom)", handleTop >= bottom)
        }
        assertHandleBelow(getString(R.string.tracking_problem_no_network))

        problem = TrackingProblem.AUTH_EXPIRED
        compose.waitForIdle()

        assertHandleBelow(getString(R.string.tracking_reauth_button))
    }

    @Test
    fun tripPanel_closesOnBack() {
        showTracking(onTheRoad, activeTrip = trip4317)
        panelHandle.performSemanticsAction(SemanticsActions.Expand)
        compose.onNodeWithText(getString(R.string.tracking_fact_run)).assertIsDisplayed()

        InstrumentationRegistry.getInstrumentation().sendKeyDownUpSync(KeyEvent.KEYCODE_BACK)
        compose.waitForIdle()

        compose.onNodeWithText(getString(R.string.tracking_fact_run)).assertIsNotDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_end_trip_button)).assertIsDisplayed()
    }

    private val atTheLastStop = TrackingState(
        active = true,
        geometry = t1,
        adherence = judged(47.6088, -122.3300, at(8, 10)),
        marks = setOf(TripMark.REACHED_LAST_STOP),
    )

    @Test
    fun statusCard_namesTheLastStopWithoutNextOnceItIsReached() {
        var tracking by mutableStateOf(atTheLastStop.copy(marks = emptySet()))
        compose.setContent { StatusArea(statusCardModel(tracking, vehicleId = "4317"), TrackingProblem.NONE, onSignIn = {}) }
        val next = compose.onNodeWithText(getString(R.string.tracking_adherence_next_stop))
        next.assertIsDisplayed()

        tracking = atTheLastStop

        next.assertDoesNotExist()
        compose.onNodeWithText("Stop ST3").assertIsDisplayed()
    }

    @Test
    fun statusCard_keepsOneHeightInEveryState() {
        val states = listOf(
            TrackingState(active = true, geometry = t1, adherence = judged(47.6045, -122.3300, at(8, 5))),
            // The longest answer, which the card shrinks to fit on one line.
            TrackingState(active = true, geometry = t1, adherence = judged(47.6045, -122.3130, at(8, 5))),
            TrackingState(active = true, geometry = t1, adherence = judged(47.6000, -122.3300, at(8, 0).plusSeconds(6000))),
            atTheLastStop,
            atTheLastStop.copy(geometry = t1.copy(fromFrequencies = true), adherence = judged(47.6090, -122.3200, at(8, 10))),
            TrackingState(active = true, geometry = t1),
            TrackingState(active = false, geometry = null),
            TrackingState(active = true, geometry = null),
        )
        var tracking by mutableStateOf(states.first())
        val heights = mutableSetOf<Int>()
        compose.setContent {
            Box(Modifier.onSizeChanged { heights += it.height }) {
                StatusArea(statusCardModel(tracking, vehicleId = "4317"), TrackingProblem.NONE, onSignIn = {})
            }
        }

        for (state in states) {
            tracking = state
            compose.waitForIdle()
        }

        // The map sits under the card, so a card that changed height would move the map with every status.
        assertEquals(1, heights.size)
    }

    // --- The problem line under the status card, and the Signed out card in its place ---

    private fun assertProblemLine(problem: TrackingProblem, title: Int, detail: Int) {
        showTracking(TrackingState(active = true, problem = problem, geometry = t1))

        compose.onNodeWithText(getString(title)).assertIsDisplayed().assert(announcedPolitely)
        compose.onNodeWithText(getString(detail)).assertIsDisplayed()
        // The status card stays above the line.
        compose.onNodeWithText(getString(R.string.tracking_adherence_waiting_for_gps)).assertIsDisplayed()
    }

    @Test
    fun trackingScreen_saysWhenThereIsNoConnection() =
        assertProblemLine(TrackingProblem.NO_NETWORK, R.string.tracking_problem_no_network, R.string.tracking_problem_no_network_detail)

    @Test
    fun trackingScreen_saysWhenThereIsNoGps() =
        assertProblemLine(TrackingProblem.NO_GPS, R.string.tracking_problem_no_gps, R.string.tracking_problem_no_gps_detail)

    @Test
    fun trackingScreen_saysWhenThePhoneClockIsWrong() =
        assertProblemLine(TrackingProblem.CLOCK_SKEW, R.string.tracking_problem_clock_skew, R.string.tracking_problem_clock_skew_detail)

    @Test
    fun trackingScreen_signedOutCardTakesTheStatusCardsPlace() {
        var signInClicked = false
        showTracking(TrackingState(active = true, problem = TrackingProblem.AUTH_EXPIRED, geometry = t1), onReauthClick = { signInClicked = true })

        compose.onNodeWithText(getString(R.string.tracking_signed_out_title))
            .assertIsDisplayed()
            .assert(SemanticsMatcher.keyIsDefined(SemanticsProperties.Heading))
        compose.onNodeWithText(getString(R.string.tracking_signed_out_message)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.tracking_adherence_waiting_for_gps)).assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.tracking_reauth_button)).performClick()
        assertTrue(signInClicked)
    }

    // --- The bus step ---

    private fun getString(resId: Int, vararg args: Any): String =
        InstrumentationRegistry.getInstrumentation().targetContext.getString(resId, *args)

    private val heading = SemanticsMatcher.keyIsDefined(SemanticsProperties.Heading)

    private val buses = listOf(VehicleDto("4317", "Bus 4317"), VehicleDto("4322", "Bus 4322"), VehicleDto("4318", "4318"))
    private val busGroups = listOf(
        BusGroup(BusSection.FAVORITES, listOf(BusTile("4317", "Bus 4317", favorite = true))),
        BusGroup(BusSection.RECENT, listOf(BusTile("4322", "Bus 4322", favorite = false))),
        BusGroup(BusSection.ALL, listOf(BusTile("4318", null, favorite = false))),
    )

    private fun showBuses(
        state: VehiclesUiState,
        onVehicleClick: (String) -> Unit = {},
        onToggleFavorite: (String) -> Unit = {},
        onRetry: () -> Unit = {},
        onSessionEnded: () -> Unit = {},
        onSignIn: () -> Unit = {},
        account: @Composable () -> Unit = {},
    ) {
        compose.setContent {
            VehicleScreenContent(state, onVehicleClick, onQueryChange = {}, onToggleFavorite, onRetry, onSessionEnded, onSignIn, account)
        }
    }

    private fun top(node: SemanticsNodeInteraction) = node.getBoundsInRoot().top

    @Test
    fun busScreen_listsTilesUnderTheirSectionsAndOpensTheOneTapped() {
        var opened: String? = null
        showBuses(VehiclesUiState.Loaded(buses, "", busGroups), onVehicleClick = { opened = it })

        compose.onNode(hasText(getString(R.string.vehicles_title)) and heading).assertIsDisplayed()
        val order = listOf(
            compose.onNode(hasText(getString(R.string.vehicles_section_favorites)) and heading),
            compose.onNode(hasText("4317") and hasClickAction()),
            compose.onNode(hasText(getString(R.string.vehicles_section_recent)) and heading),
            compose.onNode(hasText("4322") and hasClickAction()),
            compose.onNode(hasText(getString(R.string.vehicles_section_all)) and heading),
            compose.onNode(hasText("4318") and hasClickAction()),
        ).map { top(it) }
        assertEquals("each tile sits under its own section", order.sorted(), order)

        // One button, read as "4317, Bus 4317, Favorite".
        compose.onNode(
            hasText("4317") and hasText("Bus 4317") and
                SemanticsMatcher.expectValue(SemanticsProperties.Role, Role.Button) and
                SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, getString(R.string.vehicles_tile_favorite)),
        ).performClick()
        assertEquals("4317", opened)
    }

    @Test
    fun busScreen_starSaysWhatItDoesAndTogglesOnlyItsBus() {
        var opened: String? = null
        var toggled: String? = null
        showBuses(VehiclesUiState.Loaded(buses, "", busGroups), onVehicleClick = { opened = it }, onToggleFavorite = { toggled = it })

        compose.onNodeWithContentDescription(getString(R.string.vehicles_unfavorite_description, "4317")).assertIsDisplayed()
        compose.onNodeWithContentDescription(getString(R.string.vehicles_favorite_description, "4322")).performClick()
        assertEquals("4322", toggled)
        assertEquals(null, opened)
    }

    @Test
    fun busScreen_saysWhenNoBusMatchesTheSearch() {
        showBuses(VehiclesUiState.Loaded(buses, "999", emptyList()))

        compose.onNode(hasText(getString(R.string.vehicles_search_no_matches, "999")) and heading).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.vehicles_search_no_matches_detail)).assertIsDisplayed()
        compose.onNodeWithContentDescription(getString(R.string.setup_clear_search)).assertIsDisplayed()
    }

    @Test
    fun busScreen_checksAgainWhenNoBusIsAssigned() {
        var reloads = 0
        showBuses(VehiclesUiState.Loaded(emptyList(), "", emptyList()), onRetry = { reloads++ })

        compose.onNodeWithText(getString(R.string.vehicles_empty)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.vehicles_empty_detail)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.vehicles_check_again)).performClick()
        assertEquals(1, reloads)
    }

    @Test
    fun busScreen_triesAgainAfterAFailedLoad() {
        var reloads = 0
        showBuses(VehiclesUiState.Error, onRetry = { reloads++ })

        compose.onNodeWithText(getString(R.string.vehicles_error_message)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.vehicles_error_detail)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.vehicles_retry_button)).performClick()
        assertEquals(1, reloads)
    }

    @Test
    fun busScreen_reportsTheEndOfTheSession() {
        var ended = 0
        showBuses(VehiclesUiState.SessionEnded, onSessionEnded = { ended++ })

        compose.waitForIdle()
        assertEquals(1, ended)
        compose.onNodeWithText(getString(R.string.vehicles_error_message)).assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.vehicles_retry_button)).assertDoesNotExist()
    }

    @Test
    fun busScreen_tellsAViewerItCantDriveAndOffersSignIn() {
        var ended = 0
        var signIns = 0
        val slot = "account slot"
        showBuses(VehiclesUiState.ViewerAccount, onSessionEnded = { ended++ }, onSignIn = { signIns++ }, account = { Text(slot) })

        compose.onNode(hasText(getString(R.string.vehicles_viewer_title)) and heading).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.vehicles_viewer_detail)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.vehicles_retry_button)).assertDoesNotExist()
        // No one is signed in any more, so there is no account button, as on iOS.
        compose.onNodeWithText(slot).assertDoesNotExist()
        assertEquals("the message stays until the driver taps", 0, ended)
        compose.onNodeWithText(getString(R.string.login_button)).performClick()
        assertEquals(1, signIns)
    }

    @Test
    fun busScreen_showsTheSpinnerOnlyOnceTheLoadIsSlow() {
        val spinner = SemanticsMatcher.expectValue(SemanticsProperties.ProgressBarRangeInfo, ProgressBarRangeInfo.Indeterminate)
        compose.mainClock.autoAdvance = false
        showBuses(VehiclesUiState.Loading)

        compose.mainClock.advanceTimeBy(SPINNER_DELAY_MS / 2)
        compose.onNode(spinner).assertDoesNotExist()
        compose.mainClock.advanceTimeBy(SPINNER_DELAY_MS)
        compose.onNode(spinner).assertExists()
    }

    // --- The route step ---

    private fun route(id: String, short: String, longName: String = "") =
        RouteItem(id, RouteBadgeModel.of(short, "FDB71A", "000000"), longName)

    private val namedRoutes = listOf(
        route("R7", "7", "Rainier Beach - Downtown Seattle"),
        route("R8", "8", "Rainier Beach - Seattle Center"),
        route("R36", "36", "Beacon Hill - Downtown Seattle"),
    )
    private val numberedRoutes = listOf("1", "2", "3", "4", "5", "7").map { route("R$it", it) }

    private fun showRoutes(state: RoutesUiState, onRouteClick: (String) -> Unit = {}, onRetry: () -> Unit = {}) {
        compose.setContent { RoutesScreenContent(state, "4317", {}, {}, { onRouteClick(it.id) }, onQueryChange = {}, onRetry, onSessionEnded = {}, account = {}) }
    }

    @Test
    fun routesScreen_listsRecentBadgesThenEveryRouteAsARowWithItsName() {
        var opened: String? = null
        showRoutes(
            RoutesUiState.Loaded(namedRoutes, namedRoutes, recent = listOf(namedRoutes[2]), query = "", grid = false),
            onRouteClick = { opened = it },
        )

        compose.onNode(hasText(getString(R.string.routes_title)) and heading).assertIsDisplayed()
        val recentLabel = top(compose.onNode(hasText(getString(R.string.routes_section_recent)) and heading))
        val recentBadge = top(compose.onNodeWithContentDescription(getString(R.string.setup_route, "36")))
        val allLabel = top(compose.onNode(hasText(getString(R.string.routes_section_all)) and heading))
        assertTrue("the recent badge sits between its label and All routes", recentLabel < recentBadge && recentBadge < allLabel)

        // A row is one button with the route's number and name.
        compose.onNode(hasText("8") and hasText("Rainier Beach - Seattle Center") and hasClickAction()).performClick()
        assertEquals("R8", opened)
        compose.onNodeWithContentDescription(getString(R.string.setup_route, "36")).performClick()
        assertEquals("R36", opened)
    }

    @Test
    fun routesScreen_showsAGridOfBadgesWhenTheFeedNamesNoRoute() {
        var opened: String? = null
        showRoutes(RoutesUiState.Loaded(numberedRoutes, numberedRoutes, emptyList(), "", grid = true), onRouteClick = { opened = it })

        val count = InstrumentationRegistry.getInstrumentation().targetContext.resources
            .getQuantityString(R.plurals.routes_section_all_count, numberedRoutes.size, numberedRoutes.size)
        compose.onNode(hasText(count) and heading).assertIsDisplayed()
        // Four to a row: the first four badges line up, and the fifth starts the next row.
        val tops = listOf("1", "2", "3", "4", "5").map { top(compose.onNodeWithContentDescription(getString(R.string.setup_route, it))) }
        assertEquals(1, tops.take(4).distinct().size)
        assertTrue(tops[4] > tops[0])

        compose.onNodeWithContentDescription(getString(R.string.setup_route, "7")).performClick()
        assertEquals("R7", opened)
    }

    @Test
    fun routesScreen_saysWhenNoRouteMatchesTheSearch() {
        showRoutes(RoutesUiState.Loaded(namedRoutes, emptyList(), emptyList(), "999", grid = false))

        compose.onNode(hasText(getString(R.string.routes_search_no_matches, "999")) and heading).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.routes_search_no_matches_detail)).assertIsDisplayed()
    }

    @Test
    fun routesScreen_checksAgainWhenTheScheduleHasNoRoutes() {
        var reloads = 0
        showRoutes(RoutesUiState.Loaded(emptyList(), emptyList(), emptyList(), "", grid = true), onRetry = { reloads++ })

        compose.onNodeWithText(getString(R.string.routes_empty)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.routes_empty_detail)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.routes_check_again)).performClick()
        assertEquals(1, reloads)
    }

    @Test
    fun routesScreen_saysWhoToTellWhenTheServerHasNoSchedule() {
        showRoutes(RoutesUiState.NoSchedule)

        compose.onNodeWithText(getString(R.string.routes_no_schedule)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.routes_no_schedule_detail)).assertIsDisplayed()
        // Only an operator can load a schedule: there is nothing to try again.
        compose.onNodeWithText(getString(R.string.routes_retry_button)).assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.routes_check_again)).assertDoesNotExist()
    }

    @Test
    fun routesScreen_triesAgainAfterAFailedLoadAndReportsTheEndOfTheSession() {
        var reloads = 0
        var ended = 0
        var state by mutableStateOf<RoutesUiState>(RoutesUiState.Error)
        compose.setContent {
            RoutesScreenContent(
                state, "4317", {}, {}, onRouteClick = {}, onQueryChange = {}, onRetry = { reloads++ }, onSessionEnded = { ended++ }, account = {},
            )
        }

        compose.onNodeWithText(getString(R.string.routes_error_detail)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.routes_retry_button)).performClick()
        assertEquals(1, reloads)
        assertEquals(0, ended)

        state = RoutesUiState.SessionEnded
        compose.waitForIdle()
        assertEquals(1, ended)
        compose.onNodeWithText(getString(R.string.routes_error_message)).assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.routes_retry_button)).assertDoesNotExist()
    }

    // --- The run step ---

    private val badge7 = RouteBadgeModel.of("7", "FDB71A", "000000")

    /** Twenty inbound runs, every quarter hour from 5:00, the ninth under way. */
    private val inbound = (0 until 20).map { n ->
        BoardRun("in$n", "%d:%02d".format(5 + n / 4, n % 4 * 15), "Downtown Seattle", RunLabel("", ""), past = n < 8, highlight = if (n == 8) RunHighlight.NOW else null)
    }
    private val outbound = (0 until 3).map { n ->
        BoardRun("out$n", "6:%02d".format(5 + n * 20), "Mount Baker", RunLabel("", ""), past = false, highlight = if (n == 0) RunHighlight.NEXT else null)
    }
    private val inboundBoard = Board(RunDirection(0, "Downtown Seattle", "Mount Baker TC", "4th Ave & Pine St"), inbound, nowAt = 8, openAt = 7)
    private val outboundBoard = Board(RunDirection(1, "Mount Baker", "4th Ave & Pine St", "Mount Baker TC"), outbound, nowAt = null, openAt = 0)
    private val runPage = RunPage("20261008", ZoneId.of("America/Los_Angeles"), emptyList())

    private fun board(error: TripError? = null, startingRunId: String? = null, boards: List<Board> = listOf(inboundBoard, outboundBoard)) =
        RunsUiState.Loaded(runPage.copy(runs = listOf(t1Run)), boards, startBoard = 0, startingRunId = startingRunId, error = error)

    // Only its being there matters to the screen, which draws the boards.
    private val t1Run = TripRun("in0", "Downtown Seattle", 0, "A", "B", Instant.EPOCH, Instant.EPOCH, RunLabel("", ""))

    private class RunCalls {
        var tapped: String? = null
        var reloads = 0
        var triesAgain = 0
        var changeBus = 0
        var anotherRoute = 0
    }

    private fun showRuns(state: RunsUiState): RunCalls {
        val calls = RunCalls()
        compose.setContent {
            RunsScreenContent(
                state = state,
                route = badge7,
                vehicleId = "4317",
                onBack = {},
                onBusClick = {},
                onRouteClick = {},
                onRunClick = { calls.tapped = it },
                onReload = { calls.reloads++ },
                onTryAgain = { calls.triesAgain++ },
                onChangeBus = { calls.changeBus++ },
                onChooseAnotherRoute = { calls.anotherRoute++ },
                onSessionEnded = {},
                account = {},
            )
        }
        return calls
    }

    @Test
    fun runsScreen_opensAtTheRunJustGoneWithTheLineAndTheNowRunUnderIt() {
        val calls = showRuns(board())

        compose.onNode(hasText(getString(R.string.runs_title)) and heading).assertIsDisplayed()
        compose.onNode(hasText(getString(R.string.runs_row_stops, "Mount Baker TC", "4th Ave & Pine St"))).assertIsDisplayed()
        // Already there, not scrolled to: the first run of the day was never drawn.
        compose.onNodeWithText("5:00").assertDoesNotExist()
        val gone = top(compose.onNodeWithText("6:45"))
        val line = top(compose.onNodeWithContentDescription(getString(R.string.runs_badge_now)))
        val now = top(compose.onNode(hasText("7:00") and hasText(getString(R.string.runs_badge_now)) and hasClickAction()))
        assertTrue("the run just gone, then the line, then the run under way", gone < line && line < now)

        compose.onNode(hasText("7:00") and hasClickAction()).performClick()
        assertEquals("in8", calls.tapped)
    }

    @Test
    fun runsScreen_switchesDirectionAndKeepsEachOnesPlace() {
        showRuns(board())

        compose.onNode(hasText(getString(R.string.runs_direction, "Downtown Seattle")) and isSelectable()).assertIsSelected()
        compose.onNode(hasText(getString(R.string.runs_direction, "Mount Baker")) and isSelectable()).performClick()
        compose.onNode(hasText("6:05") and hasText(getString(R.string.runs_badge_next))).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.runs_row_stops, "4th Ave & Pine St", "Mount Baker TC")).assertIsDisplayed()
        compose.onNodeWithText("7:00").assertDoesNotExist()

        compose.onNode(hasText(getString(R.string.runs_direction, "Downtown Seattle")) and isSelectable()).performClick()
        compose.onNode(hasText("7:00") and hasClickAction()).assertIsDisplayed()
        compose.onNodeWithText("5:00").assertDoesNotExist()
    }

    @Test
    fun runsScreen_hasNoSwitchWhenTheRunsHaveNoDirections() {
        showRuns(board(boards = listOf(inboundBoard.copy(direction = null))))

        compose.onNode(isSelectable()).assertDoesNotExist()
        compose.onNode(hasText("7:00") and hasClickAction()).assertIsDisplayed()
    }

    @Test
    fun runsScreen_marksTheRunBeingStartedAndIgnoresTapsMeanwhile() {
        val calls = showRuns(board(startingRunId = "in8"))

        // TalkBack reads the run and that it is starting, once, as the row appears.
        compose.onNode(
            hasText("7:00") and
                SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, getString(R.string.runs_starting)) and
                SemanticsMatcher.expectValue(SemanticsProperties.LiveRegion, LiveRegionMode.Polite),
        ).assertIsDisplayed()
        compose.onNode(hasText("7:15") and hasClickAction()).assertIsNotEnabled().performClick()
        assertEquals(null, calls.tapped)
    }

    @Test
    fun runsScreen_cannotBeLeftWhileAStartIsInFlight() {
        var state by mutableStateOf(board(startingRunId = "in8"))
        val left = mutableListOf<String>()
        compose.setContent {
            // In place of the nav host's Back, which leaves the step.
            BackHandler { left += "system Back" }
            RunsScreenContent(
                state, badge7, "4317", onBack = { left += "Back" }, onBusClick = { left += "bus" },
                onRouteClick = { left += "route" }, onRunClick = {}, onReload = {}, onTryAgain = {}, onChangeBus = {},
                onChooseAnotherRoute = {}, onSessionEnded = {}, account = {},
            )
        }
        fun tryEveryWayOut() {
            // A key press does not wait for the screen to be redrawn, as a click does.
            compose.waitForIdle()
            InstrumentationRegistry.getInstrumentation().sendKeyDownUpSync(KeyEvent.KEYCODE_BACK)
            compose.onNodeWithContentDescription(getString(R.string.setup_navigate_up)).performClick()
            compose.onNode(hasText("4317") and hasClickAction()).performClick()
            compose.onNodeWithContentDescription(getString(R.string.setup_route, "7")).performClick()
            compose.waitForIdle()
        }

        tryEveryWayOut()
        assertEquals("while the start is out", emptyList<String>(), left)

        state = board(error = TripError.NETWORK)
        tryEveryWayOut()
        assertEquals("once it is refused", listOf("system Back", "Back", "bus", "route"), left)
    }

    @Test
    fun runsScreen_eachRefusalOffersTheActionThatFixesIt() {
        var state by mutableStateOf(board(error = TripError.NOT_ASSIGNED))
        val calls = RunCalls()
        compose.setContent {
            RunsScreenContent(
                state, badge7, "4317", onBack = {}, onBusClick = {}, onRouteClick = {},
                onRunClick = {}, onReload = { calls.reloads++ }, onTryAgain = { calls.triesAgain++ },
                onChangeBus = { calls.changeBus++ }, onChooseAnotherRoute = {}, onSessionEnded = {}, account = {},
            )
        }

        compose.onNode(hasText(getString(R.string.runs_error_not_assigned, "4317")) and announcedPolitely, useUnmergedTree = false)
            .assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.runs_change_bus)).performClick()
        assertEquals(1, calls.changeBus)

        state = board(error = TripError.NETWORK)
        compose.onNodeWithText(getString(R.string.runs_retry_button)).performClick()
        assertEquals(1, calls.triesAgain)

        state = board(error = TripError.TRIP_NOT_ACTIVE)
        compose.onNodeWithText(getString(R.string.runs_reload_button)).performClick()
        assertEquals(1, calls.reloads)

        state = board(error = TripError.TRIP_ACTIVE)
        compose.onNodeWithText(getString(R.string.runs_error_trip_active)).assertIsDisplayed()
        for (action in listOf(R.string.runs_change_bus, R.string.runs_retry_button, R.string.runs_reload_button)) {
            compose.onNodeWithText(getString(action)).assertDoesNotExist()
        }
    }

    @Test
    fun runsScreen_offersAnotherRouteWhenThisOneHasNoRunsToday() {
        val calls = showRuns(RunsUiState.Loaded(runPage, listOf(Board(null, emptyList(), null, 0)), 0, null, null))

        compose.onNode(hasText(getString(R.string.runs_empty, "7")) and heading).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.runs_choose_another_route)).performClick()
        assertEquals(1, calls.anotherRoute)
    }

    // A route with only a long name is read by it, set apart so that a right-to-left sentence keeps its words in order:
    // the route step's Recent badge and the run step's route chip.
    @Test
    fun aLongNameReadAloneIsSetApartRightToLeft() {
        val longOnly = RouteItem("R40", RouteBadgeModel.of("", "", "", longName = "Kencom - Kikuyu"), "Kencom - Kikuyu")
        val said = getString(R.string.setup_route, "\u2068Kencom - Kikuyu\u2069")
        var step by mutableStateOf("routes")
        compose.setContent {
            CompositionLocalProvider(LocalLayoutDirection provides LayoutDirection.Rtl) {
                if (step == "routes") {
                    RoutesScreenContent(
                        RoutesUiState.Loaded(listOf(longOnly), listOf(longOnly), recent = listOf(longOnly), query = "", grid = false),
                        "4317", {}, {}, {}, onQueryChange = {}, onRetry = {}, onSessionEnded = {}, account = {},
                    )
                } else {
                    RunsScreenContent(
                        board(), longOnly.badge, "4317", onBack = {}, onBusClick = {}, onRouteClick = {}, onRunClick = {}, onReload = {},
                        onTryAgain = {}, onChangeBus = {}, onChooseAnotherRoute = {}, onSessionEnded = {}, account = {},
                    )
                }
            }
        }
        compose.onNodeWithContentDescription(said).assertIsDisplayed()

        step = "runs"

        compose.onNodeWithContentDescription(said).assertIsDisplayed()
    }

    @Test
    fun runsScreen_saysThisRouteWhenTheRouteHasNoShortName() {
        compose.setContent {
            RunsScreenContent(
                RunsUiState.Loaded(runPage, listOf(Board(null, emptyList(), null, 0)), 0, null, null),
                RouteBadgeModel.of("", "", ""), "4317", onBack = {}, onBusClick = {}, onRouteClick = {},
                onRunClick = {}, onReload = {}, onTryAgain = {}, onChangeBus = {}, onChooseAnotherRoute = {}, onSessionEnded = {}, account = {},
            )
        }

        compose.onNode(hasText(getString(R.string.runs_empty_unnamed)) and heading).assertIsDisplayed()
    }

    @Test
    fun runsScreen_restoredWithFewerDirectionsShowsTheOneLeft() {
        val restoration = StateRestorationTester(compose)
        var compositions = 0
        restoration.setContent {
            // The restored screen loads the runs again, and on a new service day only one direction runs.
            val restored = remember { ++compositions > 1 }
            RunsScreenContent(
                if (restored) board(boards = listOf(inboundBoard)) else board(), badge7, "4317",
                onBack = {}, onBusClick = {}, onRouteClick = {}, onRunClick = {}, onReload = {}, onTryAgain = {},
                onChangeBus = {}, onChooseAnotherRoute = {}, onSessionEnded = {}, account = {},
            )
        }
        compose.onNode(hasText(getString(R.string.runs_direction, "Mount Baker")) and isSelectable()).performClick()

        restoration.emulateSavedInstanceStateRestore()

        compose.onNode(isSelectable()).assertDoesNotExist()
        compose.onNode(hasText("7:00") and hasClickAction()).assertIsDisplayed()
    }

    @Test
    fun runsScreen_triesAgainAfterAFailedLoadAndReportsTheEndOfTheSession() {
        var state by mutableStateOf<RunsUiState>(RunsUiState.Error)
        var reloads = 0
        var ended = 0
        compose.setContent {
            RunsScreenContent(
                state, badge7, "4317", onBack = {}, onBusClick = {}, onRouteClick = {},
                onRunClick = {}, onReload = { reloads++ }, onTryAgain = {}, onChangeBus = {}, onChooseAnotherRoute = {},
                onSessionEnded = { ended++ },
                account = {},
            )
        }

        compose.onNodeWithText(getString(R.string.runs_error_detail)).assertIsDisplayed()
        compose.onNodeWithText(getString(R.string.runs_retry_button)).performClick()
        assertEquals(1, reloads)
        assertEquals(0, ended)

        state = RunsUiState.SessionEnded
        compose.waitForIdle()
        assertEquals(1, ended)
        compose.onNodeWithText(getString(R.string.runs_error_message)).assertDoesNotExist()
        compose.onNodeWithText(getString(R.string.runs_retry_button)).assertDoesNotExist()
    }

    // --- The header over the route and run steps ---

    @Test
    fun setupHeader_eachChipGoesBackToItsStep() {
        var back = 0
        var bus = 0
        var routeStep = 0
        compose.setContent {
            RunsScreenContent(
                board(), badge7, "4317", onBack = { back++ }, onBusClick = { bus++ }, onRouteClick = { routeStep++ },
                onRunClick = {}, onReload = {}, onTryAgain = {}, onChangeBus = {}, onChooseAnotherRoute = {}, onSessionEnded = {}, account = {},
            )
        }

        compose.onNodeWithContentDescription(getString(R.string.setup_trip_so_far)).assertExists()
        compose.onNodeWithText(getString(R.string.setup_step_run)).assertIsDisplayed()
        compose.onNodeWithContentDescription(getString(R.string.setup_navigate_up)).performClick()
        compose.onNode(hasText("4317") and hasClickAction()).performClick()
        compose.onNodeWithContentDescription(getString(R.string.setup_route, "7")).performClick()
        assertEquals(listOf(1, 1, 1), listOf(back, bus, routeStep))
    }

    @Test
    fun setupHeader_namesTheOnlyBusWithoutOfferingToChangeIt() {
        compose.setContent {
            RoutesScreenContent(
                RoutesUiState.Loading, busId = "4317", onBack = null, onBusClick = null,
                onRouteClick = {}, onQueryChange = {}, onRetry = {}, onSessionEnded = {}, account = {},
            )
        }

        compose.onNodeWithText(getString(R.string.setup_step_route)).assertIsDisplayed()
        compose.onNodeWithContentDescription(getString(R.string.setup_navigate_up)).assertDoesNotExist()
        compose.onNode(hasText("4317")).assertIsDisplayed().assert(hasClickAction().not())
    }

    // --- The account button on the picker steps ---

    @Test
    fun setupSteps_eachDrawsTheAccountButtonAndTheBusTitleStaysLevel() {
        val slot = "account slot"
        var step by mutableStateOf("vehicles")
        compose.setContent {
            val account = @Composable { Text(slot) }
            when (step) {
                "vehicles" -> VehicleScreenContent(VehiclesUiState.Loaded(buses, "", busGroups), {}, {}, {}, {}, {}, {}, account)
                "routes" -> RoutesScreenContent(RoutesUiState.Loaded(namedRoutes, namedRoutes, emptyList(), "", grid = false), "4317", {}, {}, {}, {}, {}, {}, account)
                else -> RunsScreenContent(board(), badge7, "4317", {}, {}, {}, {}, {}, {}, {}, {}, {}, account)
            }
        }
        val titleTops = mutableMapOf<String, Float>()
        val titles = mapOf("vehicles" to R.string.vehicles_title, "routes" to R.string.routes_title, "runs" to R.string.runs_title)
        for ((name, title) in titles) {
            step = name
            compose.waitForIdle()
            compose.onNodeWithText(slot).assertIsDisplayed()
            titleTops[name] = top(compose.onNode(hasText(getString(title)) and heading)).value
        }

        // The bus step and the route step slide into each other.
        assertEquals(titleTops.getValue("routes"), titleTops.getValue("vehicles"), 0.5f)
    }

    // --- Moving between the steps ---

    @Test
    fun busScreen_aDoubleTapOpensTheRouteStepOnce() {
        lateinit var navController: NavHostController
        compose.setContent {
            navController = rememberNavController()
            NavHost(navController, startDestination = "vehicles") {
                composable("vehicles") { entry ->
                    // Wired as AppNav wires the bus step.
                    val open = remember(entry) { entry.ifResumed<String> { id -> navController.navigate("trip/$id") } }
                    VehicleScreenContent(VehiclesUiState.Loaded(buses, "", busGroups), open, {}, {}, {}, onSessionEnded = {}, onSignIn = {}, account = {})
                }
                composable("trip/{vehicleId}") {}
            }
        }

        // The second tap lands while the bus step is still fading out under the route step.
        compose.onNode(hasText("4317") and hasClickAction()).performTouchInput { doubleClick() }
        compose.waitForIdle()

        assertEquals("trip/{vehicleId}", navController.currentDestination?.route)
        assertEquals("one route step, with the bus step right behind it", "vehicles", navController.previousBackStackEntry?.destination?.route)
    }
}
