package org.onebusaway.vehicletracker.service

import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerializationException
import org.onebusaway.vehicletracker.data.AppLog
import org.onebusaway.vehicletracker.data.OFFLINE_QUEUE_CAPACITY
import org.onebusaway.vehicletracker.data.OfflineFixQueue
import org.onebusaway.vehicletracker.data.SessionStore
import org.onebusaway.vehicletracker.data.api.BoundApi
import org.onebusaway.vehicletracker.data.api.BoundApiProvider
import org.onebusaway.vehicletracker.data.api.LocationHistoryDto
import org.onebusaway.vehicletracker.data.api.TrackerApiProvider
import org.onebusaway.vehicletracker.data.api.toHistoryPoint
import org.onebusaway.vehicletracker.data.offlineQueueAccount
import org.onebusaway.vehicletracker.data.sameServer
import org.onebusaway.vehicletracker.data.tooOldToUpload
import retrofit2.HttpException
import java.io.IOException
import java.util.concurrent.atomic.AtomicInteger
import javax.inject.Inject
import javax.inject.Singleton

private const val TAG = "HistoryUploader"

/**
 * The most fixes one history upload carries, about 19 KB. The server takes up to 500, but a weak 2G signal can't get
 * that many through inside the call's timeout: the batch would be kept and start over each time, and never go.
 */
private const val HISTORY_BATCH = 80

/** Refusals a history upload would get again however often it were retried. */
private val PERMANENT_HISTORY_REFUSALS = setOf(400, 403, 404)

/** What one [HistoryUploader] call did with the queue. */
enum class HistoryUpload {
    /** Nothing was queued, once fixes too old to upload were dropped. */
    NOTHING_QUEUED,

    /** One batch left the queue: the server took it, or refused it for good. */
    BATCH_SENT,

    /** The batch failed for now and stays queued. */
    KEPT,

    /** Nobody is signed in to the account the fixes were queued under, so they stay queued. */
    NOT_SIGNED_IN,
}

/**
 * Uploads the fixes [OfflineFixQueue] holds, one batch per call, for both [TripReporter] and
 * [BacklogUploadJob]. One upload runs at a time across the two: a batch stays at the front of the
 * queue until it has gone, so two uploads at once would both send it.
 */
@Singleton
class HistoryUploader private constructor(
    private val boundApiProvider: (expectedServerUrl: String, expectedAccount: String) -> BoundApi?,
    private val sessionStore: SessionStore,
    private val offlineQueue: OfflineFixQueue,
    private val sentCounter: SentCounter,
) {
    @Inject
    constructor(
        boundApiProvider: BoundApiProvider,
        sessionStore: SessionStore,
        offlineQueue: OfflineFixQueue,
        sentCounter: SentCounter,
    ) : this({ _, expectedAccount -> boundApiProvider.forAccount(expectedAccount) }, sessionStore, offlineQueue, sentCounter)

    constructor(
        apiProvider: TrackerApiProvider,
        sessionStore: SessionStore,
        offlineQueue: OfflineFixQueue,
        sentCounter: SentCounter,
    ) : this({ expectedServerUrl, _ -> BoundApi(expectedServerUrl, apiProvider.get()) }, sessionStore, offlineQueue, sentCounter)
    private val lock = Mutex()

    /** How many [BacklogDrain]s are working through the queue: see [jobRunning]. */
    private val drains = AtomicInteger()

    /**
     * Whether [BacklogUploadJob] is working through the queue, the pauses between its batches included. The job
     * says so here because JobScheduler, before Android 14, can't tell a job that is running from one that is waiting.
     * A count, not a flag: a job JobScheduler has stopped can finish stopping after the one it started next has begun.
     */
    val jobRunning: Boolean get() = drains.get() > 0

    /** Runs [drain], the job's work through the queue, with [jobRunning] true until it ends. */
    suspend fun <T> whileJobRuns(drain: suspend () -> T): T {
        drains.incrementAndGet()
        try {
            return drain()
        } finally {
            drains.decrementAndGet()
        }
    }

    /** Uploads one batch, unless another upload is on its way: null then. */
    suspend fun uploadIfIdle(nowEpochSec: Long): HistoryUpload? {
        if (!lock.tryLock()) return null
        try {
            return uploadOneBatch(nowEpochSec)
        } finally {
            lock.unlock()
        }
    }

    /** Uploads one batch, after any upload on its way. */
    suspend fun upload(nowEpochSec: Long): HistoryUpload = lock.withLock { uploadOneBatch(nowEpochSec) }

    /**
     * Uploads the oldest queued fixes for one trip, and adds those the server took to that trip's sent count. The
     * server says only how many of a batch it skipped, not which, so a batch never mixes two trips.
     *
     * A batch the server refuses for good (bad data, a vehicle no longer assigned, a server without the endpoint) is
     * dropped; one that fails for now (no connection, an expired sign-in, the rate limit, a server error) stays for the
     * next try.
     *
     * @throws IOException when the queue's file can't be read or updated.
     */
    private suspend fun uploadOneBatch(nowEpochSec: Long): HistoryUpload {
        // The fixes go with whatever session and server the app has now. Sign in claims the queue for the
        // incoming driver before saving their session, so checking both here ensures both agree.
        val session = sessionStore.session.first()
        val serverUrl = session.serverUrl ?: return HistoryUpload.NOT_SIGNED_IN
        val email = session.email ?: return HistoryUpload.NOT_SIGNED_IN
        if (session.token == null) return HistoryUpload.NOT_SIGNED_IN
        val account = offlineQueueAccount(serverUrl, email)
        if (offlineQueue.owner() != account) {
            return HistoryUpload.NOT_SIGNED_IN
        }
        // The whole queue, as more fixes than a batch holds can be too old, and none of those is sent.
        var queued = offlineQueue.oldest(OFFLINE_QUEUE_CAPACITY)
        val expired = queued.takeWhile { tooOldToUpload(it.timestamp, nowEpochSec) }
        if (expired.isNotEmpty()) {
            offlineQueue.remove(expired)
            queued = offlineQueue.oldest(HISTORY_BATCH)
        }
        val oldest = queued.firstOrNull() ?: return HistoryUpload.NOTHING_QUEUED
        val vehicleId = oldest.vehicleId
        val points = queued.take(HISTORY_BATCH).takeWhile { it.vehicleId == vehicleId && it.tripDbId == oldest.tripDbId }
        // Re-check before talking to the server so an interleaved sign-in or sign-out while reading
        // the queue never uploads these fixes under another driver or to another server.
        if (!hasSession(account)) return HistoryUpload.NOT_SIGNED_IN
        val bound = boundApiProvider(serverUrl, account)
        if (bound == null || !sameServer(bound.serverUrl, serverUrl)) {
            return if (hasSession(account)) HistoryUpload.KEPT else HistoryUpload.NOT_SIGNED_IN
        }
        var taken = 0
        try {
            val answer = bound.api.postLocationHistory(LocationHistoryDto(vehicleId, points.map { it.toHistoryPoint() }))
            taken = points.size - answer.invalid - answer.ignored
        } catch (e: HttpException) {
            if (e.code() !in PERMANENT_HISTORY_REFUSALS) {
                AppLog.w(TAG, "Keeping queued fixes after HTTP ${e.code()}", e)
                return HistoryUpload.KEPT
            }
            AppLog.w(TAG, "Dropping ${points.size} queued fixes after HTTP ${e.code()}", e)
        } catch (e: SerializationException) {
            // Taken, but the answer can't be read, so how many were skipped is not known: none are counted.
            AppLog.w(TAG, "Could not read the answer to a history upload", e)
        } catch (e: IOException) {
            AppLog.w(TAG, "Keeping queued fixes after network failure", e)
            return if (hasSession(account)) HistoryUpload.KEPT else HistoryUpload.NOT_SIGNED_IN
        }
        if (offlineQueue.owner() != account) {
            return HistoryUpload.BATCH_SENT
        }
        // Android can stop the job between the two, and the fixes would be gone without being counted.
        withContext(NonCancellable) {
            offlineQueue.remove(points)
            // Only once they have left the queue, so fixes that can't leave it, and go again, are not counted twice.
            oldest.tripDbId?.let { sentCounter.add(it, taken) }
        }
        return HistoryUpload.BATCH_SENT
    }

    private suspend fun hasSession(expectedAccount: String): Boolean {
        val current = sessionStore.session.first()
        val url = current.serverUrl ?: return false
        val email = current.email ?: return false
        return current.token != null &&
            offlineQueueAccount(url, email) == expectedAccount &&
            offlineQueue.owner() == expectedAccount
    }
}
