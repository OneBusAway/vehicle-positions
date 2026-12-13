package org.onebusaway.vehicletracker.service

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.onebusaway.vehicletracker.data.FakeOfflineFixQueue
import org.onebusaway.vehicletracker.data.FakeSessionStore
import org.onebusaway.vehicletracker.data.FileOfflineFixQueue
import org.onebusaway.vehicletracker.data.IssuedTokens
import org.onebusaway.vehicletracker.data.MAX_HISTORY_AGE_SEC
import org.onebusaway.vehicletracker.data.OccupancyStatus
import org.onebusaway.vehicletracker.data.OfflineFixQueue
import org.onebusaway.vehicletracker.data.issuedAt
import org.onebusaway.vehicletracker.data.offlineQueueAccount
import org.onebusaway.vehicletracker.data.reportsWaiting
import org.onebusaway.vehicletracker.data.api.ApiFactory
import org.onebusaway.vehicletracker.data.api.BoundApi
import org.onebusaway.vehicletracker.data.api.BoundApiProvider
import org.onebusaway.vehicletracker.data.api.LocationHistoryDto
import org.onebusaway.vehicletracker.data.api.LocationReportDto
import org.onebusaway.vehicletracker.data.api.LoginResponse
import org.onebusaway.vehicletracker.data.api.TrackerApi
import org.onebusaway.vehicletracker.di.ApiHolder

class HistoryUploaderTest {
    @get:Rule val tmp = TemporaryFolder()

    // A full queue makes room for a new fix by evicting its oldest, which may be in the batch on its way. Removing the
    // batch by its size then took the new fix too, though it was never sent.
    @Test fun `a fix added to a full queue during an upload stays queued`() = runTest {
        val api = SlowHistoryApi()
        val started = CompletableDeferred<List<Long>>()
        val watched = object : TrackerApi by api {
            override suspend fun postLocationHistory(body: LocationHistoryDto) {
                started.complete(body.points.map { it.timestamp })
                api.postLocationHistory(body)
            }
        }
        val queue = FileOfflineFixQueue(tmp.newFile(), capacity = 3)
        (1001L..1003L).forEach { queue.add(queuedFix("van-1", timestamp = it)) }
        val uploader = uploaderFor(watched, queue)

        val upload = async { uploader.upload(nowEpochSec = 1020L) }
        assertEquals("the whole queue is on its way", listOf(1001L, 1002L, 1003L), started.await())
        queue.add(queuedFix("van-1", timestamp = 1004L))
        assertEquals("the add evicted 1001", listOf(1002L, 1003L, 1004L), queue.oldest(10).map { it.timestamp })
        api.finishUploads.complete(Unit)

        assertEquals(HistoryUpload.BATCH_SENT, upload.await())
        assertEquals("only the unsent fix is left", listOf(1004L), queue.oldest(10).map { it.timestamp })
    }

    // POST /api/v1/locations/history refuses a field it does not know with a 400, for which the batch is dropped.
    @Test fun `a history upload leaves out the occupancy its fixes were recorded with`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse().setResponseCode(201).setBody("""{"saved":2,"invalid":0}"""))
        val queue = FakeOfflineFixQueue()
        queue.add(queuedFix("van-1", timestamp = 1001L).copy(occupancyStatus = OccupancyStatus.FULL))
        queue.add(queuedFix("van-1", timestamp = 1002L))
        val uploader = uploaderFor(ApiFactory { "jwt" }.create(server.url("/").toString()), queue)

        assertEquals(HistoryUpload.BATCH_SENT, uploader.upload(nowEpochSec = 1020L))

        assertEquals(1, server.requestCount)
        val points = Json.parseToJsonElement(server.takeRequest().body.readUtf8()).jsonObject.getValue("points").jsonArray
        assertEquals(2, points.size)
        points.forEach { assertFalse(it.jsonObject.containsKey("occupancy_status")) }
        server.shutdown()
    }

    // A phone coming out of a dead zone is often on weak 2G, about 2,500 bytes a second up. A batch that can't go inside
    // the call's ten second timeout there is kept and starts over each time, so it never goes. Eight seconds leaves room
    // for headers, long trip ids and a live report on the same link.
    @Test fun `a full batch fits the call's timeout on weak 2G, and the next batch takes the rest`() = runTest {
        val server = MockWebServer().apply { start() }
        repeat(2) { server.enqueue(MockResponse().setResponseCode(201).setBody("""{"saved":80,"invalid":0}""")) }
        val queue = FakeOfflineFixQueue()
        repeat(120) { queue.add(fixAsThePhoneTakesIt(timestamp = 1001L + it)) }
        val uploader = uploaderFor(ApiFactory { "jwt" }.create(server.url("/").toString()), queue)

        assertEquals(HistoryUpload.BATCH_SENT, uploader.upload(nowEpochSec = 1200L))

        assertEquals(1, server.requestCount)
        val full = server.takeRequest()
        assertTrue("${full.bodySize} bytes", full.bodySize <= 8 * 2_500)
        assertEquals((1001L..1080L).toList(), timestampsIn(full))

        assertEquals(HistoryUpload.BATCH_SENT, uploader.upload(nowEpochSec = 1200L))

        assertEquals(2, server.requestCount)
        assertEquals((1081L..1120L).toList(), timestampsIn(server.takeRequest()))
        assertEquals(0, queue.queued.size)
        server.shutdown()
    }

    @Test fun `more fixes too old than a batch holds are all dropped unsent`() = runTest {
        val now = 1_000_000L
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse().setResponseCode(201).setBody("""{"saved":2,"invalid":0}"""))
        val queue = FakeOfflineFixQueue()
        repeat(600) { queue.add(queuedFix("van-1", timestamp = now - MAX_HISTORY_AGE_SEC - 600 + it)) }
        queue.add(queuedFix("van-1", timestamp = now - 20))
        queue.add(queuedFix("van-1", timestamp = now - 10))
        val uploader = uploaderFor(ApiFactory { "jwt" }.create(server.url("/").toString()), queue)

        assertEquals(HistoryUpload.BATCH_SENT, uploader.upload(nowEpochSec = now))

        assertEquals(1, server.requestCount)
        assertEquals(listOf(now - 20, now - 10), timestampsIn(server.takeRequest()))
        assertEquals(0, queue.queued.size)
        server.shutdown()
    }

    // Android gives the bearing, speed and accuracy as floats, which are long once written as doubles.
    private fun fixAsThePhoneTakesIt(timestamp: Long) = queuedFix("van-1", timestamp).copy(
        tripId = "trip-0830-weekday",
        latitude = -1.2921347,
        longitude = 36.8219462,
        bearing = 182.34567f.toDouble(),
        speed = 8.513333f.toDouble(),
        accuracy = 3.7900925f.toDouble(),
    )

    private fun timestampsIn(upload: RecordedRequest): List<Long> =
        Json.parseToJsonElement(upload.body.readUtf8()).jsonObject.getValue("points").jsonArray
            .map { it.jsonObject.getValue("timestamp").toString().toLong() }

    // What the waiting count says will send is what goes: both ask tooOldToUpload. Read at one fixed moment, so no
    // clock tick between queueing the fixes and uploading them can move one across the limit.
    @Test fun `a fix at the age limit is sent and one a second older dropped, as the count said`() = runTest {
        val now = 1_000_000L
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse().setResponseCode(201).setBody("""{"saved":1,"invalid":0}"""))
        val queue = FakeOfflineFixQueue()
        queue.add(queuedFix("van-1", timestamp = now - MAX_HISTORY_AGE_SEC - 1))
        queue.add(queuedFix("van-1", timestamp = now - MAX_HISTORY_AGE_SEC))
        val uploader = uploaderFor(ApiFactory { "jwt" }.create(server.url("/").toString()), queue)
        val counted = reportsWaiting(queue.contents.value, signedInDriver, now)?.count

        assertEquals(HistoryUpload.BATCH_SENT, uploader.upload(nowEpochSec = now))

        assertEquals(1, server.requestCount)
        val points = Json.parseToJsonElement(server.takeRequest().body.readUtf8()).jsonObject.getValue("points").jsonArray
        val sent = points.map { it.jsonObject.getValue("timestamp").toString().toLong() }
        assertEquals("only the fix at the limit", listOf(now - MAX_HISTORY_AGE_SEC), sent)
        assertEquals("the count said as many", points.size, counted)
        assertEquals("the older one dropped, not kept", 0, queue.queued.size)
        server.shutdown()
    }

    @Test fun `an account switch while reading the queue aborts the upload before sending`() = runTest {
        val api = SlowHistoryApi().apply { finishUploads.complete(Unit) }
        val inner = FileOfflineFixQueue(tmp.newFile()).apply {
            claimFor(signedInAccount)
            add(queuedFix("van-1", timestamp = 1001L))
        }
        val readGate = CompletableDeferred<Unit>()
        val readingStarted = CompletableDeferred<Unit>()
        val queue = object : OfflineFixQueue by inner {
            override suspend fun oldest(max: Int): List<LocationReportDto> {
                val items = inner.oldest(max)
                readingStarted.complete(Unit)
                readGate.await()
                return items
            }
        }
        val sessions = FakeSessionStore().apply { state.value = signedInDriver }
        val uploader = HistoryUploader(BoundApiProvider { BoundApi(signedInDriver.serverUrl!!, api) }, sessions, queue)

        val upload = async { uploader.upload(nowEpochSec = 1020L) }
        readingStarted.await()
        sessions.saveLogin(
            "https://other.example.org/",
            "ben@example.org",
            LoginResponse(accessToken = "jwt-b", refreshToken = "r-b", expiresIn = 900).issuedAt(1010L),
        )
        readGate.complete(Unit)

        assertEquals(HistoryUpload.NOT_SIGNED_IN, upload.await())
        assertEquals(emptyList<String>(), api.uploads)
        assertEquals(listOf(1001L), inner.oldest(10).map { it.timestamp })
    }

    @Test fun `a bound API pointing at another server than the session refuses to upload`() = runTest {
        val api = SlowHistoryApi().apply { finishUploads.complete(Unit) }
        val queue = FileOfflineFixQueue(tmp.newFile()).apply {
            claimFor(signedInAccount)
            add(queuedFix("van-1", timestamp = 1001L))
        }
        val sessions = FakeSessionStore().apply { state.value = signedInDriver }
        val mismatched = HistoryUploader(BoundApiProvider { BoundApi("https://other.example.org/", api) }, sessions, queue)

        assertEquals(HistoryUpload.KEPT, mismatched.upload(nowEpochSec = 1020L))
        assertEquals(emptyList<String>(), api.uploads)
        assertEquals(listOf(1001L), queue.oldest(10).map { it.timestamp })
    }

    @Test fun `a queue claimed by another account during an in-flight upload is not emptied afterwards`() = runTest {
        val api = SlowHistoryApi()
        val uploadStarted = CompletableDeferred<Unit>()
        val watched = object : TrackerApi by api {
            override suspend fun postLocationHistory(body: LocationHistoryDto) {
                uploadStarted.complete(Unit)
                api.postLocationHistory(body)
            }
        }
        val queue = FileOfflineFixQueue(tmp.newFile()).apply {
            claimFor(signedInAccount)
            add(queuedFix("van-1", timestamp = 1001L))
        }
        val sessions = FakeSessionStore().apply { state.value = signedInDriver }
        val uploader = HistoryUploader(BoundApiProvider { BoundApi(signedInDriver.serverUrl!!, watched) }, sessions, queue)

        val upload = async { uploader.upload(nowEpochSec = 1020L) }
        uploadStarted.await()
        val benAccount = offlineQueueAccount("https://other.example.org/", "ben@example.org")
        sessions.saveLogin(
            "https://other.example.org/",
            "ben@example.org",
            LoginResponse(accessToken = "jwt-b", refreshToken = "r-b", expiresIn = 900).issuedAt(1010L),
        )
        queue.claimFor(benAccount)
        queue.add(queuedFix("van-1", timestamp = 1001L))
        api.finishUploads.complete(Unit)

        assertEquals(HistoryUpload.BATCH_SENT, upload.await())
        assertEquals(listOf(1001L), queue.oldest(10).map { it.timestamp })
    }

    @Test fun `a same-server account switch after session check aborts HTTP credentials without sending`() = runTest {
        val server = MockWebServer().apply { start() }
        val serverUrl = server.url("/").toString()
        val aliceAccount = offlineQueueAccount(serverUrl, "alice@example.org")
        val queue = FileOfflineFixQueue(tmp.newFile()).apply {
            claimFor(aliceAccount)
            add(queuedFix("van-1", timestamp = 1001L))
        }
        val sessions = FakeSessionStore().apply {
            runBlocking {
                saveLogin(
                    serverUrl,
                    "alice@example.org",
                    LoginResponse(accessToken = "jwt-a", refreshToken = "r-a", expiresIn = 900).issuedAt(1000L),
                )
            }
        }
        val holder = ApiHolder(sessions, CoroutineScope(Job().apply { cancel() }), clock = { 1010L })
        holder.api() // Seed cached session with Alice on this server before the race.
        val switchingProvider = object : BoundApiProvider {
            override fun get(): BoundApi? = holder.boundApi()
            override fun forAccount(expectedAccount: String): BoundApi? {
                val bound = holder.boundApiForAccount(expectedAccount)
                // Simulate Ben signing in on the same server after hasSession passed and before AuthInterceptor runs.
                runBlocking {
                    sessions.saveLogin(
                        serverUrl,
                        "ben@example.org",
                        LoginResponse(accessToken = "jwt-b", refreshToken = "r-b", expiresIn = 900).issuedAt(1015L),
                    )
                }
                return bound
            }
        }
        val uploader = HistoryUploader(switchingProvider, sessions, queue)

        val result = uploader.upload(nowEpochSec = 1020L)

        assertEquals(HistoryUpload.NOT_SIGNED_IN, result)
        assertEquals("Alice's fixes must never be sent with Ben's bearer token", 0, server.requestCount)
        assertEquals(listOf(1001L), queue.oldest(10).map { it.timestamp })
        server.shutdown()
    }

    @Test fun `a same-account token refresh while reading the queue still uploads cleanly`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse().setResponseCode(201).setBody("""{"saved":1,"invalid":0}"""))
        val serverUrl = server.url("/").toString()
        val account = offlineQueueAccount(serverUrl, "alice@example.org")
        val inner = FileOfflineFixQueue(tmp.newFile()).apply {
            claimFor(account)
            add(queuedFix("van-1", timestamp = 1001L))
        }
        val sessions = FakeSessionStore().apply {
            runBlocking {
                saveLogin(
                    serverUrl,
                    "alice@example.org",
                    LoginResponse(accessToken = "jwt-1", refreshToken = "r-1", expiresIn = 900).issuedAt(1000L),
                )
            }
        }
        val rotatingQueue = object : OfflineFixQueue by inner {
            override suspend fun oldest(max: Int): List<LocationReportDto> {
                val items = inner.oldest(max)
                sessions.saveRefreshed(IssuedTokens("jwt-2", "r-2", 1900L, 1010L), spentRefreshToken = "r-1")
                return items
            }
        }
        val holder = ApiHolder(sessions, CoroutineScope(Job().apply { cancel() }), clock = { 1015L })
        val boundProvider = object : BoundApiProvider {
            override fun get(): BoundApi? = holder.boundApi()
            override fun forAccount(expectedAccount: String): BoundApi? = holder.boundApiForAccount(expectedAccount)
        }
        val uploader = HistoryUploader(boundProvider, sessions, rotatingQueue)

        val result = uploader.upload(nowEpochSec = 1020L)

        assertEquals(HistoryUpload.BATCH_SENT, result)
        assertEquals(1, server.requestCount)
        assertEquals("Bearer jwt-2", server.takeRequest().getHeader("Authorization"))
        assertEquals(emptyList<Long>(), inner.oldest(10).map { it.timestamp })
        server.shutdown()
    }
}
