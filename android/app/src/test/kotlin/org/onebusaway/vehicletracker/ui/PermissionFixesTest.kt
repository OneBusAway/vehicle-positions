package org.onebusaway.vehicletracker.ui

import android.os.Build
import androidx.lifecycle.SavedStateHandle
import org.junit.Assert.assertEquals
import org.junit.Test
import org.onebusaway.vehicletracker.ui.permissions.Fix
import org.onebusaway.vehicletracker.ui.permissions.PermissionAnswers
import org.onebusaway.vehicletracker.ui.permissions.PermissionRow
import org.onebusaway.vehicletracker.ui.permissions.afterAsking
import org.onebusaway.vehicletracker.ui.permissions.answerLocationOff
import org.onebusaway.vehicletracker.ui.permissions.fixOf
import org.onebusaway.vehicletracker.ui.permissions.onlyInSettingsOn

/** What a tap on a row of Permission check does, how an answer from Android changes it, and where that is kept. */
class PermissionFixesTest {
    private val none = emptySet<PermissionRow>()

    @Test
    fun `Android is asked about every row but location services`() {
        for (row in PermissionRow.entries) {
            assertEquals("$row", if (row == PermissionRow.LOCATION_SERVICES) Fix.TURN_ON else Fix.ALLOW, fixOf(row, none))
        }
    }

    @Test
    fun `a row only the settings can change opens them, and location services never does`() {
        assertEquals(Fix.OPEN_SETTINGS, fixOf(PermissionRow.NOTIFICATIONS, setOf(PermissionRow.NOTIFICATIONS)))
        assertEquals(Fix.ALLOW, fixOf(PermissionRow.LOCATION, setOf(PermissionRow.NOTIFICATIONS)))
        assertEquals(Fix.TURN_ON, fixOf(PermissionRow.LOCATION_SERVICES, PermissionRow.entries.toSet()))
    }

    // Below Android 13 there is no prompt for notifications, so only the phone's settings can turn them back on.
    @Test
    fun `below Android 13 notifications are only in the settings, and from 13 Android is asked`() {
        assertEquals(setOf(PermissionRow.NOTIFICATIONS), onlyInSettingsOn(Build.VERSION_CODES.S_V2, none))
        assertEquals(setOf(PermissionRow.LOCATION, PermissionRow.NOTIFICATIONS), onlyInSettingsOn(Build.VERSION_CODES.O, setOf(PermissionRow.LOCATION)))
        assertEquals(none, onlyInSettingsOn(Build.VERSION_CODES.TIRAMISU, none))
        assertEquals(Fix.OPEN_SETTINGS, fixOf(PermissionRow.NOTIFICATIONS, onlyInSettingsOn(Build.VERSION_CODES.S_V2, none)))
    }

    // Android's prompt can't turn a blocked trip channel back on, so the row opens the phone's settings (#716's review).
    @Test
    fun `a trip channel to turn back on puts notifications in the settings on any Android`() {
        assertEquals(setOf(PermissionRow.NOTIFICATIONS), onlyInSettingsOn(Build.VERSION_CODES.TIRAMISU, none, channelsToTurnOn = listOf("tracking")))
        assertEquals(Fix.OPEN_SETTINGS, fixOf(PermissionRow.NOTIFICATIONS, onlyInSettingsOn(Build.VERSION_CODES.BAKLAVA, none, listOf("tracking_attention"))))
    }

    @Test
    fun `a first refusal can be asked about again`() {
        assertEquals(none, none.afterAsking(PermissionRow.LOCATION, allowed = false, rationale = true))
    }

    @Test
    fun `an ask Android would not show again leaves the settings, for that row alone`() {
        assertEquals(setOf(PermissionRow.LOCATION), none.afterAsking(PermissionRow.LOCATION, allowed = false, rationale = false))
        val notifications = setOf(PermissionRow.NOTIFICATIONS)
        assertEquals(notifications + PermissionRow.LOCATION, notifications.afterAsking(PermissionRow.LOCATION, allowed = false, rationale = false))
    }

    @Test
    fun `an allowed row can be asked about again should it be taken away`() {
        assertEquals(none, setOf(PermissionRow.LOCATION).afterAsking(PermissionRow.LOCATION, allowed = true, rationale = false))
    }

    @Test
    fun `nothing is only in the settings until Android has answered`() {
        assertEquals(none, PermissionAnswers(SavedStateHandle()).onlyInSettings.value)
    }

    @Test
    fun `a refusal for good is kept in the activity's saved state, for the answers read back from it`() {
        val saved = SavedStateHandle()
        PermissionAnswers(saved).answered(PermissionRow.LOCATION, allowed = false, rationale = false)

        assertEquals(setOf(PermissionRow.LOCATION), PermissionAnswers(saved).onlyInSettings.value)
    }

    @Test
    fun `each answer changes its own row`() {
        val answers = PermissionAnswers(SavedStateHandle())
        answers.answered(PermissionRow.LOCATION, allowed = false, rationale = false)
        answers.answered(PermissionRow.NOTIFICATIONS, allowed = false, rationale = false)

        answers.answered(PermissionRow.LOCATION, allowed = true, rationale = false)

        assertEquals(setOf(PermissionRow.NOTIFICATIONS), answers.onlyInSettings.value)
    }

    // Turn on location, then Back or a rotation before Play services answers: its launcher is gone by then.
    @Test
    fun `location off is not answered once the page that asked has gone`() {
        val done = mutableListOf<String>()

        answerLocationOff(Exception("location is off"), pageShown = false, ask = { done += "ask" }, openSettings = { done += "settings" })

        assertEquals(emptyList<String>(), done)
    }

    @Test
    fun `location off with no prompt to show opens the location settings while the page is up`() {
        val done = mutableListOf<String>()

        answerLocationOff(Exception("location is off"), pageShown = true, ask = { done += "ask" }, openSettings = { done += "settings" })

        assertEquals(listOf("settings"), done)
    }
}
