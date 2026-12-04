package org.onebusaway.vehicletracker.data

import androidx.datastore.core.CorruptionException
import androidx.datastore.core.handlers.ReplaceFileCorruptionHandler
import androidx.datastore.preferences.core.PreferenceDataStoreFactory
import androidx.datastore.preferences.core.Preferences
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.test.runTest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File

/** The app's preference files when one on the phone can't be read, as after a write cut short when the battery died. */
class AppPreferencesTest {
    @get:Rule val tempFolder = TemporaryFolder()

    private val scopes = mutableListOf<CoroutineScope>()

    @After fun tearDown() = scopes.forEach { it.cancel() }

    /** A file that is not a preferences file: a varint that never ends. */
    private fun unreadable() = File(tempFolder.newFolder(), "vehicle_prefs.preferences_pb").apply { writeBytes(ByteArray(16) { -1 }) }

    private fun vehiclePrefs(file: File, corruptionHandler: ReplaceFileCorruptionHandler<Preferences>?) = DataStoreVehiclePrefsStore(
        PreferenceDataStoreFactory.create(
            corruptionHandler = corruptionHandler,
            scope = CoroutineScope(Job() + Dispatchers.IO).also { scopes += it },
            produceFile = { file },
        ),
    )

    @Test fun `an unreadable file starts over empty, and keeps what is saved after`() = runTest {
        val store = vehiclePrefs(unreadable(), startsOverWhenCorrupt("vehicle_prefs"))

        assertEquals(emptySet<String>(), store.favorites.first())
        store.toggleFavorite("van-2")
        assertEquals(setOf("van-2"), store.favorites.first())
    }

    // What the vehicle step did on every open before: the read threw.
    @Test fun `without it an unreadable file throws on every read`() = runTest {
        val store = vehiclePrefs(unreadable(), corruptionHandler = null)

        val thrown = runCatching { store.favorites.first() }.exceptionOrNull()

        assertTrue("threw $thrown", thrown is CorruptionException)
    }
}
