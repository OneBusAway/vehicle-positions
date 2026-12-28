package org.onebusaway.vehicletracker.service

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.yield
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.FakeOfflineFixQueue
import org.onebusaway.vehicletracker.data.FakeSessionStore
import org.onebusaway.vehicletracker.data.FakeTripStateStore
import org.onebusaway.vehicletracker.data.FileOfflineFixQueue
import org.onebusaway.vehicletracker.data.IssuedTokens
import org.onebusaway.vehicletracker.data.MAX_HISTORY_AGE_SEC
import org.onebusaway.vehicletracker.data.OccupancyStatus
import org.onebusaway.vehicletracker.data.OfflineFixQueue
import org.onebusaway.vehicletracker.data.TrackingRepository
import org.onebusaway.vehicletracker.data.issuedAt
import org.onebusaway.vehicletracker.data.offlineQueueAccount
import org.onebusaway.vehicletracker.data.reportsWaiting
import org.onebusaway.vehicletracker.data.api.ApiFactory
import org.onebusaway.vehicletracker.data.api.BoundApi
import org.onebusaway.vehicletracker.data.api.BoundApiProvider
import org.onebusaway.vehicletracker.data.api.HistoryUploadedDto
import org.onebusaway.vehicletracker.data.api.LocationHistoryDto
import org.onebusaway.vehicletracker.data.api.LocationReportDto
import org.onebusaway.vehicletracker.data.api.LoginResponse
import org.onebusaway.vehicletracker.data.api.TrackerApi
import org.onebusaway.vehicletracker.di.ApiHolder
import java.io.IOException

class HistoryUploaderTest {
    @get:Rule val tmp = TemporaryFolder()

    // A full queue makes room for a new fix by evicting its oldest, which may be in the batch on its way. Removing the
    // batch by its size then took the new fix too, though it was never sent.
    @Test fun `a fix added to a full queue during an upload stays queued`() = runTest {
        val api = SlowHistoryApi()
        val started = CompletableDeferred<List<Long>>()
        val watched = object : TrackerApi by api {
            override suspend fun postLocationHistory(body: LocationHistoryDto): HistoryUploadedDto {
                started.complete(body.points.map { it.timestamp })
                return api.postLocationHistory(body)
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
    @Test fun `a history upload leaves out the occupancy and the trip its fixes were queued with`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"saved":2,"invalid":0}""").build())
        val queue = FakeOfflineFixQueue()
        queue.add(queuedFix("van-1", timestamp = 1001L).copy(occupancyStatus = OccupancyStatus.FULL, tripDbId = 7L))
        queue.add(queuedFix("van-1", timestamp = 1002L).copy(tripDbId = 7L))
        val uploader = uploaderFor(ApiFactory { "jwt" }.create(server.url("/").toString()), queue)

        assertEquals(HistoryUpload.BATCH_SENT, uploader.upload(nowEpochSec = 1020L))

        assertEquals(1, server.requestCount)
        val points = Json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject.getValue("points").jsonArray
        assertEquals(2, points.size)
        points.forEach {
            assertFalse(it.jsonObject.containsKey("occupancy_status"))
            assertFalse(it.jsonObject.containsKey("local_trip_db_id"))
        }
        server.close()
    }

    @Test fun `an expired fix behind newer ones is dropped before upload`() = runTest {
        val now = 1_000_000L
        MockWebServer().use { server ->
            server.start()
            server.enqueue(MockResponse.Builder().code(201).body("""{"saved":2,"invalid":0}""").build())
            val recent = listOf(now - 20, now - 10)
            val file = tmp.newFile()
            val queue = FileOfflineFixQueue(file)
            listOf(recent[0], now - MAX_HISTORY_AGE_SEC - 1, recent[1]).forEach {
                queue.add(queuedFix("van-1", timestamp = it))
            }
            val uploader = uploaderFor(ApiFactory { "jwt" }.create(server.url("/").toString()), queue)
            val counted = reportsWaiting(queue.contents.first(), signedInDriver, now)?.count

            assertEquals(HistoryUpload.BATCH_SENT, uploader.upload(nowEpochSec = now))

            assertEquals(1, server.requestCount)
            assertEquals("one expired fix was never sent", recent, timestampsIn(server.takeRequest()))
            assertEquals("waiting count agrees with the request", recent.size, counted)
            assertTrue(FileOfflineFixQueue(file).oldest(10).isEmpty())
        }
    }


    // A phone coming out of a dead zone is often on weak 2G, about 2,500 bytes a second up. A batch that can't go inside
    // the call's ten second timeout there is kept and starts over each time, so it never goes. Eight seconds leaves room
    // for headers, long trip ids and a live report on the same link.
    @Test fun `a full batch fits the call's timeout on weak 2G, and the next batch takes the rest`() = runTest {
        val server = MockWebServer().apply { start() }
        repeat(2) { server.enqueue(MockResponse.Builder().code(201).body("""{"saved":80,"invalid":0}""").build()) }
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
        server.close()
    }

    @Test fun `more fixes too old than a batch holds are all dropped unsent`() = runTest {
        val now = 1_000_000L
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"saved":2,"invalid":0}""").build())
        val queue = FakeOfflineFixQueue()
        repeat(600) { queue.add(queuedFix("van-1", timestamp = now - MAX_HISTORY_AGE_SEC - 600 + it)) }
        queue.add(queuedFix("van-1", timestamp = now - 20))
        queue.add(queuedFix("van-1", timestamp = now - 10))
        val uploader = uploaderFor(ApiFactory { "jwt" }.create(server.url("/").toString()), queue)

        assertEquals(HistoryUpload.BATCH_SENT, uploader.upload(nowEpochSec = now))

        assertEquals(1, server.requestCount)
        assertEquals(listOf(now - 20, now - 10), timestampsIn(server.takeRequest()))
        assertEquals(0, queue.queued.size)
        server.close()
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
        Json.parseToJsonElement(upload.body!!.utf8()).jsonObject.getValue("points").jsonArray
            .map { it.jsonObject.getValue("timestamp").toString().toLong() }

    // What the waiting count says will send is what goes: both ask tooOldToUpload. Read at one fixed moment, so no
    // clock tick between queueing the fixes and uploading them can move one across the limit.
    @Test fun `a fix at the age limit is sent and one a second older dropped, as the count said`() = runTest {
        val now = 1_000_000L
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"saved":1,"invalid":0}""").build())
        val queue = FakeOfflineFixQueue()
        queue.add(queuedFix("van-1", timestamp = now - MAX_HISTORY_AGE_SEC - 1))
        queue.add(queuedFix("van-1", timestamp = now - MAX_HISTORY_AGE_SEC))
        val uploader = uploaderFor(ApiFactory { "jwt" }.create(server.url("/").toString()), queue)
        val counted = reportsWaiting(queue.contents.value, signedInDriver, now)?.count

        assertEquals(HistoryUpload.BATCH_SENT, uploader.upload(nowEpochSec = now))

        assertEquals(1, server.requestCount)
        val points = Json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject.getValue("points").jsonArray
        val sent = points.map { it.jsonObject.getValue("timestamp").toString().toLong() }
        assertEquals("only the fix at the limit", listOf(now - MAX_HISTORY_AGE_SEC), sent)
        assertEquals("the count said as many", points.size, counted)
        assertEquals("the older one dropped, not kept", 0, queue.queued.size)
        server.close()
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
            override suspend fun oldestForUpload(max: Int, account: String, nowEpochSec: Long): List<LocationReportDto>? {
                val items = inner.oldestForUpload(max, account, nowEpochSec)
                readingStarted.complete(Unit)
                readGate.await()
                return items
            }
        }
        val sessions = FakeSessionStore().apply { state.value = signedInDriver }
        val uploader = HistoryUploader(BoundApiProvider { BoundApi(signedInDriver.serverUrl!!, api) }, sessions, queue, uncounted())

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
        val mismatched = HistoryUploader(BoundApiProvider { BoundApi("https://other.example.org/", api) }, sessions, queue, uncounted())

        assertEquals(HistoryUpload.KEPT, mismatched.upload(nowEpochSec = 1020L))
        assertEquals(emptyList<String>(), api.uploads)
        assertEquals(listOf(1001L), queue.oldest(10).map { it.timestamp })
    }

    @Test fun `a queue claimed by another account during an in-flight upload is not emptied afterwards`() = runTest {
        val api = SlowHistoryApi()
        val uploadStarted = CompletableDeferred<Unit>()
        val watched = object : TrackerApi by api {
            override suspend fun postLocationHistory(body: LocationHistoryDto): HistoryUploadedDto {
                uploadStarted.complete(Unit)
                return api.postLocationHistory(body)
            }
        }
        val queue = FileOfflineFixQueue(tmp.newFile()).apply {
            claimFor(signedInAccount)
            add(queuedFix("van-1", timestamp = 1001L))
        }
        val sessions = FakeSessionStore().apply { state.value = signedInDriver }
        val uploader = HistoryUploader(BoundApiProvider { BoundApi(signedInDriver.serverUrl!!, watched) }, sessions, queue, uncounted())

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
        val uploader = HistoryUploader(switchingProvider, sessions, queue, uncounted())

        val result = uploader.upload(nowEpochSec = 1020L)

        assertEquals(HistoryUpload.NOT_SIGNED_IN, result)
        assertEquals("Alice's fixes must never be sent with Ben's bearer token", 0, server.requestCount)
        assertEquals(listOf(1001L), queue.oldest(10).map { it.timestamp })
        server.close()
    }

    @Test fun `a same-account token refresh while reading the queue still uploads cleanly`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"saved":1,"invalid":0}""").build())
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
            override suspend fun oldestForUpload(max: Int, account: String, nowEpochSec: Long): List<LocationReportDto>? {
                val items = inner.oldestForUpload(max, account, nowEpochSec)
                sessions.saveRefreshed(IssuedTokens("jwt-2", "r-2", 1900L, 1010L), spentRefreshToken = "r-1")
                return items
            }
        }
        val holder = ApiHolder(sessions, CoroutineScope(Job().apply { cancel() }), clock = { 1015L })
        val boundProvider = object : BoundApiProvider {
            override fun get(): BoundApi? = holder.boundApi()
            override fun forAccount(expectedAccount: String): BoundApi? = holder.boundApiForAccount(expectedAccount)
        }
        val uploader = HistoryUploader(boundProvider, sessions, rotatingQueue, uncounted())

        val result = uploader.upload(nowEpochSec = 1020L)

        assertEquals(HistoryUpload.BATCH_SENT, result)
        assertEquals(1, server.requestCount)
        assertEquals("Bearer jwt-2", server.takeRequest().headers["Authorization"])
        assertEquals(emptyList<Long>(), inner.oldest(10).map { it.timestamp })
        server.close()
    }

    // --- What an upload adds to the trip's sent count ---

    private val trip = ActiveTrip(7L, "trip-0830", "van-1", "5", "20260804", 100L)
    private fun storing(trip: ActiveTrip, sent: Int) = FakeTripStateStore().apply {
        tripState.value = trip
        sentState = trip.tripDbId to sent
    }

    private fun queuedOnTrip(vararg timestamps: Long) = FakeOfflineFixQueue().apply {
        timestamps.forEach { queued.addLast(queuedFix("van-1", timestamp = it).copy(tripDbId = trip.tripDbId)) }
    }

    // The app was killed during the outage: the job uploads by itself, before the driver has resumed the trip.
    @Test fun `an upload with no trip being tracked is added to the count kept for the trip`() = runTest {
        val api = SlowHistoryApi().apply { finishUploads.complete(Unit) }
        val tracking = TrackingRepository()
        val trips = storing(trip, sent = 26)
        val counter = SentCounter(tracking, trips)

        uploaderFor(api, queuedOnTrip(1001L, 1002L, 1003L), counter = counter).upload(nowEpochSec = 1020L)

        assertEquals(trip.tripDbId to 29, trips.sentState)
        assertEquals("nothing shows it yet", 0, tracking.state.value.fixesSent)
        counter.carryOn(trip.tripDbId)
        assertEquals("Resume shows it", 29, tracking.state.value.fixesSent)
    }

    @Test fun `fixes that can't leave the queue are counted once, when they do`() = runTest {
        val api = SlowHistoryApi().apply { finishUploads.complete(Unit) }
        val inner = queuedOnTrip(1001L, 1002L)
        var diskFull = true
        val queue = object : OfflineFixQueue by inner {
            override suspend fun remove(fixes: List<LocationReportDto>) = if (diskFull) throw IOException("No space left on device") else inner.remove(fixes)
        }
        val trips = storing(trip, sent = 26)
        val uploader = uploaderFor(api, queue, counter = SentCounter(TrackingRepository(), trips))

        assertTrue(runCatching { uploader.upload(nowEpochSec = 1020L) }.exceptionOrNull() is IOException)
        assertEquals(trip.tripDbId to 26, trips.sentState)

        diskFull = false
        uploader.upload(nowEpochSec = 1020L)
        assertEquals(trip.tripDbId to 28, trips.sentState)
    }

    // Android can stop the backlog job at any moment, which cancels its upload.
    @Test fun `an upload cancelled as its fixes leave the queue still counts them`() = runTest {
        val api = SlowHistoryApi().apply { finishUploads.complete(Unit) }
        val inner = queuedOnTrip(1001L, 1002L)
        lateinit var upload: Job
        val queue = object : OfflineFixQueue by inner {
            override suspend fun remove(fixes: List<LocationReportDto>) {
                inner.remove(fixes)
                upload.cancel()
                yield()
            }
        }
        val trips = storing(trip, sent = 26)
        val uploader = uploaderFor(api, queue, counter = SentCounter(TrackingRepository(), trips))

        upload = launch { uploader.upload(nowEpochSec = 1020L) }
        upload.join()

        assertEquals(trip.tripDbId to 28, trips.sentState)
    }

    // A fix can be on the server already: its live report got through and only the answer was lost, so the phone kept
    // it, not counted. The server leaves it out of saved, but it is one of the trip's reports all the same.
    @Test fun `the count is of the fixes the server has, and an answer it can't read counts nothing`() = runTest {
        for ((answer, counted) in listOf(
            """{"saved":3,"invalid":0,"ignored":0}""" to 29,
            """{"saved":1,"invalid":0,"ignored":0}""" to 29,
            """{"saved":1,"invalid":1,"ignored":1}""" to 27,
            "<html>sign in</html>" to 26,
        )) {
            val server = MockWebServer().apply { start() }
            server.enqueue(MockResponse.Builder().code(201).body(answer).build())
            val queue = queuedOnTrip(1001L, 1002L, 1003L)
            val trips = storing(trip, sent = 26)
            val api = ApiFactory { "jwt" }.create(server.url("/").toString())

            val upload = uploaderFor(api, queue, counter = SentCounter(TrackingRepository(), trips)).upload(nowEpochSec = 1020L)

            assertEquals(answer, HistoryUpload.BATCH_SENT, upload)
            assertEquals(answer, trip.tripDbId to counted, trips.sentState)
            assertEquals("$answer: the batch is gone from the queue", 0, queue.queued.size)
            server.close()
        }
    }
}
