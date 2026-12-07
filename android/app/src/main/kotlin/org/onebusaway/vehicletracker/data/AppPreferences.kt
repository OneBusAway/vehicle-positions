package org.onebusaway.vehicletracker.data

import android.content.Context
import androidx.datastore.core.CorruptionException
import androidx.datastore.core.DataStore
import androidx.datastore.core.handlers.ReplaceFileCorruptionHandler
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.emptyPreferences
import androidx.datastore.preferences.preferencesDataStore
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.catch
import java.io.IOException
import kotlin.properties.ReadOnlyProperty

private const val TAG = "AppPreferences"

/** One of the app's preference files, named [name], as `preferencesDataStore` makes it, but [startsOverWhenCorrupt]. */
internal fun appPreferences(name: String): ReadOnlyProperty<Context, DataStore<Preferences>> =
    preferencesDataStore(name, corruptionHandler = startsOverWhenCorrupt(name))

/**
 * A preference file the phone can't read, as after a write cut short when the battery died, is replaced by an empty
 * one. Left as it is, every read throws, and a screen that reads it crashes the app each time it opens. Empty is what
 * a fresh install has, so what the file held is asked for or chosen again.
 */
internal fun startsOverWhenCorrupt(name: String) = ReplaceFileCorruptionHandler { e ->
    AppLog.w(TAG, "Started $name over: it could not be read", e)
    emptyPreferences()
}

/**
 * Reads from [DataStore.data], logging an [IOException] (other than [CorruptionException], which
 * [startsOverWhenCorrupt] handles when configured) and emitting [emptyPreferences] so callers and
 * screen collectors start empty instead of crashing.
 */
internal fun Flow<Preferences>.orEmptyOnIoFailure(tag: String, what: String): Flow<Preferences> =
    catch { e ->
        if (e !is IOException || e is CorruptionException) throw e
        AppLog.w(tag, "Could not read $what", e)
        emit(emptyPreferences())
    }
