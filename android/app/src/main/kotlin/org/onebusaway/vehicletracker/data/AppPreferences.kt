package org.onebusaway.vehicletracker.data

import android.content.Context
import androidx.datastore.core.CorruptionException
import androidx.datastore.core.DataStore
import androidx.datastore.core.handlers.ReplaceFileCorruptionHandler
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.emptyPreferences
import androidx.datastore.preferences.preferencesDataStore
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.emitAll
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.onEach
import kotlinx.coroutines.flow.retryWhen
import java.io.IOException
import kotlin.properties.ReadOnlyProperty
import kotlin.time.Duration
import kotlin.time.Duration.Companion.seconds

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

/** Initial and maximum backoffs when reading an unreadable preference file hits an I/O failure. */
internal val PREFS_RETRY_INITIAL_DELAY = 1.seconds
internal val PREFS_RETRY_MAX_DELAY = 16.seconds

/**
 * Reads from [DataStore.data], logging a non-corruption [IOException] once, emitting
 * [emptyPreferences], and retrying with capped backoff so collectors recover once storage can be
 * read again. [CorruptionException] (handled by [startsOverWhenCorrupt] when configured) and
 * non-I/O failures still propagate.
 *
 * The failures are counted since the last read that worked, not for the life of the collector, as `retryWhen`'s own
 * count is. A screen's collector lives for hours: counted that way, a failure long after one that recovered was not
 * logged, and waited the longest backoff before its first retry.
 *
 * So a file that reads and fails by turns never backs off past [initialDelay], and logs each failure. That is meant:
 * each is a new failure after a read that worked, and one read a second is no load on the phone.
 */
internal fun Flow<Preferences>.retryWithEmptyOnIoFailure(
    tag: String,
    what: String,
    initialDelay: Duration = PREFS_RETRY_INITIAL_DELAY,
    maxDelay: Duration = PREFS_RETRY_MAX_DELAY,
    retriesCorruption: Boolean = false,
): Flow<Preferences> = flow {
    var failures = 0
    emitAll(
        this@retryWithEmptyOnIoFailure
            .onEach { failures = 0 }
            .retryWhen { e, _ ->
                val isRetryable = if (retriesCorruption) e is IOException else (e is IOException && e !is CorruptionException)
                if (!isRetryable) return@retryWhen false
                if (failures == 0) AppLog.w(tag, "Could not read $what", e)
                emit(emptyPreferences())
                val multiplier = 1 shl failures.coerceAtMost(4)
                failures++
                delay(minOf(initialDelay * multiplier, maxDelay))
                true
            },
    )
}.distinctUntilChanged()
