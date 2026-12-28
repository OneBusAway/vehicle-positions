package org.onebusaway.vehicletracker.data

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.filterNotNull
import kotlinx.coroutines.flow.onStart
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import org.onebusaway.vehicletracker.data.api.LocationReportDto
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.nio.file.Files
import java.nio.file.StandardCopyOption
import java.security.MessageDigest
import java.util.Locale

/**
 * A day of fixes at one every ten seconds. A phone out of coverage for longer than that loses its
 * oldest fixes first; the server takes none older than a day anyway.
 */
const val OFFLINE_QUEUE_CAPACITY = 8_640

/**
 * How old a queued fix may be and still be uploaded: the server takes a day, less a margin for the
 * phone's clock and the time the upload takes.
 */
const val MAX_HISTORY_AGE_SEC = 24 * 3600L - 600L

/** The first second at which a fix taken at [timestampEpochSec] is too old to upload. */
fun tooOldToUploadFrom(timestampEpochSec: Long) = timestampEpochSec + MAX_HISTORY_AGE_SEC + 1

/**
 * Whether a fix taken at [timestampEpochSec] is too old to upload at [nowEpochSec]. The uploads drop such fixes
 * rather than send them, and the waiting count leaves them out, so the two agree.
 */
fun tooOldToUpload(timestampEpochSec: Long, nowEpochSec: Long) = nowEpochSec >= tooOldToUploadFrom(timestampEpochSec)

/**
 * Reports the phone could not send for want of a connection, oldest first, kept to be uploaded
 * for location history once it can (`POST /api/v1/locations/history`). They never go to the
 * realtime feed: by then they describe where the bus was, not where it is.
 */
interface OfflineFixQueue {
    suspend fun add(report: LocationReportDto)
    suspend fun oldest(max: Int): List<LocationReportDto>

    /** Drops expired fixes and returns the next [max] fixes in queue order, or null if the owner changed. */
    suspend fun oldestForUpload(max: Int, account: String, nowEpochSec: Long): List<LocationReportDto>?

    /**
     * Removes [fixes], a run [oldest] returned, once they have been sent or dropped. A full queue may have evicted
     * some of them since; those are skipped, so no fix added since is taken in their place.
     */
    suspend fun remove(fixes: List<LocationReportDto>)

    /**
     * Hands the queue to [account], the driver who just signed in. Fixes queued under anyone else
     * are dropped: they would upload under this driver's token and be stored as this driver's.
     */
    suspend fun claimFor(account: String)

    /**
     * Hands a queue with no owner to [account], dropping nothing. For the session restored at launch: a driver who
     * signed in on a build without the queue was never handed it, so the fixes queued since have no owner, and
     * [claimFor] at their next sign-in would take them for another account's. A queue that has an owner keeps it.
     */
    suspend fun claimIfUnowned(account: String)

    /** The account the queue was last handed to, or null when it has no owner. As [offlineQueueAccount] gives it. */
    suspend fun owner(): String?

    /**
     * When the queued fixes were taken and whose they are, as they are now and again after every change. The fixes
     * are read when this is first collected, if nothing has read them yet.
     */
    val contents: Flow<QueueContents>
}

/** What [OfflineFixQueue] holds: when each fix was taken, oldest first, and the account it was last handed to. */
data class QueueContents(val timestamps: List<Long>, val owner: String?)

/** The server as the queue and the saved map compare it: the same base URL with or without a trailing slash. */
fun normalizedServerUrl(serverUrl: String) = serverUrl.trimEnd('/')

/**
 * The account [OfflineFixQueue.claimFor] compares: the same server and email however they were typed, as a SHA-256.
 * The queue only compares it, and its file outlives Sign out, so the email is never written in the clear.
 */
fun offlineQueueAccount(serverUrl: String, email: String) = sha256Hex("${normalizedServerUrl(serverUrl)} ${email.trim().lowercase()}")

private fun sha256Hex(text: String): String =
    MessageDigest.getInstance("SHA-256").digest(text.toByteArray()).joinToString("") { "%02x".format(Locale.ROOT, it) }

private val SHA256_HEX = Regex("[0-9a-f]{64}")

/**
 * Keeps the queue as one JSON report per line in [file], so it survives the tracking service and
 * the process being stopped. An add appends a line; a removal rewrites the file beside the real
 * one and renames it over, as [FileTripGeometryStore] does, so a crash never leaves it truncated.
 * Takes a [File] rather than a `Context` so it can be tested on the JVM.
 */
class FileOfflineFixQueue(
    private val file: File,
    private val capacity: Int = OFFLINE_QUEUE_CAPACITY,
) : OfflineFixQueue {
    private val json = Json { ignoreUnknownKeys = true }
    private val temp = File("${file.path}.tmp")
    private val ownerFile = File("${file.path}.owner")
    private val ownerTemp = File("${file.path}.owner.tmp")
    private val mutex = Mutex()
    private var queue: ArrayDeque<LocationReportDto>? = null

    /** The owner as last read or written, read with [queue]. */
    private var knownOwner: String? = null

    /** Null until the fixes have been read. */
    private val held = MutableStateFlow<QueueContents?>(null)

    override val contents: Flow<QueueContents> = held
        .onStart {
            if (held.value != null) return@onStart
            try {
                locked { }
            } catch (e: IOException) {
                // Then nothing shows as waiting. The uploads read the same file, and fail the same way.
                AppLog.w(TAG, "Could not read the queued fixes", e)
            }
        }
        .filterNotNull()

    override suspend fun add(report: LocationReportDto): Unit = locked { q ->
        if (q.size >= capacity) {
            val next = ArrayDeque(q)
            next.addLast(report)
            repeat(next.size - capacity) { next.removeFirst() }
            rewrite(next)
            replaceQueue(q, next)
        } else {
            file.appendText(json.encodeToString(LocationReportDto.serializer(), report) + "\n")
            q.addLast(report)
        }
    }

    override suspend fun oldest(max: Int): List<LocationReportDto> = locked { q -> q.take(max) }

    override suspend fun oldestForUpload(max: Int, account: String, nowEpochSec: Long): List<LocationReportDto>? = locked { q ->
        if (readOwner() != account) return@locked null
        if (q.any { tooOldToUpload(it.timestamp, nowEpochSec) }) {
            val next = ArrayDeque(q.filterNot { tooOldToUpload(it.timestamp, nowEpochSec) })
            rewrite(next)
            replaceQueue(q, next)
        }
        q.take(max)
    }

    // A fix is known by its vehicle and timestamp. The run was the front of the queue when it was read, and fixes
    // have only left from the front or joined at the back since, so what is left of it is still the front.
    override suspend fun remove(fixes: List<LocationReportDto>): Unit = locked { q ->
        val next = ArrayDeque(q)
        for (fix in fixes) {
            val first = next.firstOrNull() ?: break
            if (first.vehicleId == fix.vehicleId && first.timestamp == fix.timestamp) next.removeFirst()
        }
        rewrite(next)
        replaceQueue(q, next)
    }

    override suspend fun claimFor(account: String): Unit = locked { q ->
        if (readOwner() == account) return@locked
        if (q.isNotEmpty()) {
            AppLog.w(TAG, "Dropping ${q.size} fixes queued under another account")
            rewrite(ArrayDeque())
            q.clear()
        }
        writeOwner(account)
        knownOwner = account
    }

    private fun replaceQueue(target: ArrayDeque<LocationReportDto>, source: ArrayDeque<LocationReportDto>) {
        target.clear()
        target.addAll(source)
    }

    // Leaves the fixes unread: only the owner file matters, and this runs before the first screen shows.
    override suspend fun claimIfUnowned(account: String) = withContext(Dispatchers.IO) {
        mutex.withLock {
            try {
                if (readOwner() != null) return@withLock
                writeOwner(account)
                // Once the fixes have been read; before then, reading them reads the owner too.
                queue?.let { q ->
                    knownOwner = account
                    held.value = QueueContents(q.map { it.timestamp }, account)
                }
            } catch (e: IOException) {
                // The next sign-in then drops the fixes, as it would have without this claim.
                AppLog.w(TAG, "Could not record or read who owns the queued fixes", e)
            }
        }
    }

    override suspend fun owner(): String? = withContext(Dispatchers.IO) {
        mutex.withLock { readOwner() }
    }

    private suspend fun <T> locked(block: (ArrayDeque<LocationReportDto>) -> T): T = withContext(Dispatchers.IO) {
        mutex.withLock {
            val q = queue ?: load().also { queue = it }
            // Even when the block fails partway: what it changed in memory is what the uploads read next.
            try {
                block(q)
            } finally {
                held.value = QueueContents(q.map { it.timestamp }, knownOwner)
            }
        }
    }

    private fun load(): ArrayDeque<LocationReportDto> {
        knownOwner = readOwner()
        if (!file.exists()) return ArrayDeque()
        // A line cut short by a crash mid-append is skipped, not allowed to cost the rest.
        val text = file.readText()
        val lines = text.lines().filter { it.isNotBlank() }
        val loaded = lines.mapNotNullTo(ArrayDeque()) { line ->
            runCatching { json.decodeFromString(LocationReportDto.serializer(), line) }
                .onFailure { AppLog.w(TAG, "Skipping an unreadable queued fix", it) }
                .getOrNull()
        }
        // Left in place, the cut-short line would join the next append and cost that fix too.
        if (loaded.size != lines.size || (text.isNotEmpty() && !text.endsWith("\n"))) rewrite(loaded)
        return loaded
    }

    /**
     * Who owns the queue, as [offlineQueueAccount] gives it. A build before it was hashed wrote the server and email in
     * the clear, the same text it hashes, so that is hashed now and written back: the email leaves the phone at the next
     * launch, which reads the queue, and the queue stays its driver's.
     */
    private fun readOwner(): String? {
        val stored = ownerFile.takeIf { it.exists() }?.readText()?.takeIf { it.isNotBlank() } ?: return null
        if (SHA256_HEX.matches(stored)) return stored
        val hashed = sha256Hex(stored)
        try {
            writeOwner(hashed)
        } catch (e: IOException) {
            // Hashed here all the same, so the queue is still the driver's; the next read tries again.
            AppLog.w(TAG, "Could not hash who owns the queued fixes", e)
        }
        return hashed
    }

    private fun writeOwner(account: String) = writeAtomically(ownerTemp, ownerFile) { out ->
        out.write(account.toByteArray())
    }

    private fun rewrite(q: ArrayDeque<LocationReportDto>) = writeAtomically(temp, file) { out ->
        q.forEach { out.write((json.encodeToString(LocationReportDto.serializer(), it) + "\n").toByteArray()) }
    }

    private fun writeAtomically(staging: File, target: File, write: (FileOutputStream) -> Unit) {
        FileOutputStream(staging).use { out ->
            write(out)
            out.fd.sync()
        }
        Files.move(staging.toPath(), target.toPath(), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING)
    }

    private companion object {
        const val TAG = "OfflineFixQueue"
    }
}
