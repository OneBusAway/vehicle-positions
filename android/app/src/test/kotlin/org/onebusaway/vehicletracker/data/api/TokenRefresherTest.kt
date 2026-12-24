package org.onebusaway.vehicletracker.data.api

import androidx.datastore.core.DataStore
import androidx.datastore.preferences.core.PreferenceDataStoreFactory
import androidx.datastore.preferences.core.Preferences
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.onStart
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.MediaType.Companion.toMediaType
import mockwebserver3.Dispatcher
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import mockwebserver3.SocketEffect
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.onebusaway.vehicletracker.data.ApiError
import org.onebusaway.vehicletracker.data.AuthRepository
import org.onebusaway.vehicletracker.data.EncryptedSessionStore
import org.onebusaway.vehicletracker.data.FakeCryptor
import org.onebusaway.vehicletracker.data.FakeOfflineFixQueue
import org.onebusaway.vehicletracker.data.FakeSessionStore
import org.onebusaway.vehicletracker.data.FakeTripStateStore
import org.onebusaway.vehicletracker.data.FakeVehiclePrefsStore
import org.onebusaway.vehicletracker.data.IssuedTokens
import org.onebusaway.vehicletracker.data.Session
import org.onebusaway.vehicletracker.data.SessionStore
import org.onebusaway.vehicletracker.data.VehicleRepository
import org.onebusaway.vehicletracker.data.jwtFor
import org.onebusaway.vehicletracker.di.ApiHolder
import org.onebusaway.vehicletracker.service.FakeBacklogUploadScheduler
import org.onebusaway.vehicletracker.ui.vehicles.VehicleViewModel
import org.onebusaway.vehicletracker.ui.vehicles.VehiclesUiState
import retrofit2.HttpException
import java.io.File
import java.io.IOException
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

/**
 * Drives [TokenRefresher] the way the app does: through [ApiHolder] and the client [ApiFactory]
 * builds, against a [MockWebServer] that answers like the real one.
 *
 * Every [ApiHolder] here seeds its cached token once and never updates it, the furthest a copy can
 * lag the store. The refresher must work from the store regardless.
 */
class TokenRefresherTest {
    @get:Rule val tempFolder = TemporaryFolder()

    private val server = MockWebServer()
    private val fake = FakeServer()
    private val sessions = FakeSessionStore()
    private val scopes = mutableListOf<CoroutineScope>()
    private lateinit var serverUrl: String

    @Before fun setUp() {
        server.dispatcher = fake
        server.start()
        serverUrl = server.url("/").toString()
        sessions.state.value = Session(serverUrl, "a1", ISSUED_AT, "r1", ISSUED_AT + 900)
    }

    @After fun tearDown() {
        server.close()
        scopes.forEach { it.cancel() }
    }

    private fun holder(store: SessionStore = sessions, now: Long = NOW, clock: () -> Long = { now }) =
        ApiHolder(store, CoroutineScope(Job().apply { cancel() }), clock)

    private fun newDataStore(): DataStore<Preferences> = PreferenceDataStoreFactory.create(
        scope = CoroutineScope(Job() + Dispatchers.IO).also { scopes += it },
        produceFile = { File(tempFolder.newFolder(), "session.preferences_pb") },
    )

    /** Every request the server got, in order. Call once, after the requests are done. */
    private fun recorded(): List<RecordedRequest> = List(server.requestCount) { server.takeRequest() }

    private fun List<RecordedRequest>.refreshes() = filter { it.target == "/api/v1/auth/refresh" }

    @Test fun `a 401 refreshes once and sends the request again with the new token`() = runTest {
        assertEquals(emptyList<VehicleDto>(), holder().api().myVehicles())

        val requests = recorded()
        assertEquals(3, requests.size)
        val (rejected, refresh, retry) = requests
        assertEquals("Bearer a1", rejected.headers["Authorization"])
        assertEquals("/api/v1/auth/refresh", refresh.target)
        assertEquals("""{"refresh_token":"r1"}""", refresh.body!!.utf8())
        assertEquals("application/json", refresh.headers["Content-Type"]!!.toMediaType().let { "${it.type}/${it.subtype}" })
        assertNull("the refresh must not carry the access token", refresh.headers["Authorization"])
        assertEquals("Bearer a2", retry.headers["Authorization"])
        assertEquals(Session(serverUrl, "a2", NOW, "r2", NOW + 900), sessions.state.value)
    }

    // Issue #166's race: each report that gets a 401 refreshing on its own would present r1 twice,
    // and the second use revokes every refresh token the driver holds.
    @Test fun `two requests that get a 401 together refresh once`() = runBlocking {
        val bothRejected = CountDownLatch(2)
        fake.onUnauthorized = { bothRejected.countDown() }
        // Holds the new pair back until both requests have their 401, so both want a refresh at once.
        fake.refreshReply = { if (bothRejected.await(5, TimeUnit.SECONDS)) pair("a2", "r2") else MockResponse.Builder().code(500).build() }
        val api = holder().api()

        val results = List(2) { async(Dispatchers.IO) { api.myVehicles() } }.awaitAll()

        assertEquals(List(2) { emptyList<VehicleDto>() }, results)
        val requests = recorded()
        assertEquals(1, requests.refreshes().size)
        assertEquals(2, requests.count { it.target == "/api/v1/vehicles" && it.headers["Authorization"] == "Bearer a2" })
    }

    @Test fun `a 401 after another request has refreshed is sent again with the stored token, without refreshing`() = runTest {
        val holder = holder()
        holder.api() // seeds the cached copy with a1
        sessions.state.value = sessions.state.value.copy(token = "a2", refreshToken = "r2")

        holder.api().myVehicles()

        val requests = recorded()
        assertEquals(listOf("Bearer a1", "Bearer a2"), requests.map { it.headers["Authorization"] })
        assertTrue(requests.refreshes().isEmpty())
    }

    private fun sessionOf(token: String, expiresAt: Long = NOW + 900) = Session(serverUrl, token, expiresAt - 900, "r1", expiresAt)

    private suspend fun uploadHistory(holder: ApiHolder): Throwable? =
        runCatching { holder.api().postLocationHistory(LocationHistoryDto("van-1", emptyList())) }.exceptionOrNull()

    // A driver can sign out, and the next one sign in, while an upload of the first one's reports is out on a slow
    // connection. The sign-out ended its token, so it gets a 401, and the stored token is by then the next driver's.
    @Test fun `a 401 that lands after the next driver has signed in is not sent again as them`() = runTest {
        sessions.state.value = sessionOf(MARIA)
        fake.accepted = OMAR
        fake.onUnauthorized = { sessions.state.value = sessionOf(OMAR) }

        val failure = uploadHistory(holder())

        assertEquals(401, (failure as? HttpException)?.code())
        assertEquals(listOf("Bearer $MARIA"), recorded().map { it.headers["Authorization"] })
    }

    @Test fun `a 401 that lands after the same driver has signed in again is sent again with the new token`() = runTest {
        val again = "${MARIA}2"
        sessions.state.value = sessionOf(MARIA)
        fake.accepted = again
        fake.onUnauthorized = { sessions.state.value = sessionOf(again) }

        assertNull(uploadHistory(holder()))

        assertEquals(listOf("Bearer $MARIA", "Bearer $again"), recorded().map { it.headers["Authorization"] })
    }

    @Test fun `a request due an early refresh never goes with the next driver's token`() =
        requestDueEarlyThenNextDriver(sessionOf(OMAR, expiresAt = DUE + 900))

    @Test fun `a request due an early refresh never renews the next driver's token to go with it`() =
        requestDueEarlyThenNextDriver(sessionOf(OMAR, expiresAt = DUE + 30))

    /** The request is made under MARIA's token, and [next] is stored by the time it looks for a fresher one. */
    private fun requestDueEarlyThenNextDriver(next: Session) = runTest {
        sessions.state.value = sessionOf(MARIA, expiresAt = ISSUED_AT + 900)
        fake.accepted = OMAR
        val holder = holder(now = DUE)
        holder.api() // seeds the cached copy with MARIA's, due now
        sessions.state.value = next

        val failure = uploadHistory(holder)

        assertEquals(401, (failure as? HttpException)?.code())
        val requests = recorded()
        assertEquals(listOf("/api/v1/locations/history"), requests.map { it.target })
        assertEquals("Bearer $MARIA", requests.single().headers["Authorization"])
        assertEquals(next, sessions.state.value)
    }

    @Test fun `a 401 that lands after another server has signed in with the same driver id is not sent again as them`() = runTest {
        val otherServer = MockWebServer().apply { start() }
        try {
            val driverOneHere = jwtFor("1")
            val driverOneElsewhere = "${jwtFor("1")}-b"
            sessions.state.value = sessionOf(driverOneHere)
            fake.accepted = driverOneElsewhere
            fake.onUnauthorized = {
                sessions.state.value = sessionOf(driverOneElsewhere).copy(serverUrl = otherServer.url("/").toString())
            }

            val failure = uploadHistory(holder())

            assertEquals(401, (failure as? HttpException)?.code())
            assertEquals(listOf("Bearer $driverOneHere"), recorded().map { it.headers["Authorization"] })
            assertEquals(0, otherServer.requestCount)
        } finally {
            otherServer.close()
        }
    }

    @Test fun `a request due an early refresh never uses or renews another server's token with the same driver id`() = runTest {
        val otherServer = MockWebServer().apply { start() }
        try {
            val driverOneHere = jwtFor("1")
            val driverOneElsewhere = "${jwtFor("1")}-b"
            sessions.state.value = sessionOf(driverOneHere, expiresAt = ISSUED_AT + 900)
            fake.accepted = driverOneElsewhere
            val holder = holder(now = DUE)
            holder.api() // seeds the cached copy with server A's token, due now
            val next = Session(otherServer.url("/").toString(), driverOneElsewhere, DUE, "r-other", DUE + 30)
            sessions.state.value = next

            val failure = uploadHistory(holder)

            assertEquals(401, (failure as? HttpException)?.code())
            val requests = recorded()
            assertEquals(listOf("/api/v1/locations/history"), requests.map { it.target })
            assertEquals("Bearer $driverOneHere", requests.single().headers["Authorization"])
            assertEquals(0, otherServer.requestCount)
            assertEquals(next, sessions.state.value)
        } finally {
            otherServer.close()
        }
    }

    @Test fun `a refused refresh drops the refresh token, keeps the access token, and the 401 reaches the caller`() = runTest {
        fake.refreshReply = { unauthorized("invalid or expired refresh token") }
        val holder = holder()
        val vehicles = VehicleRepository(TrackerApiProvider(holder::api), sessions)

        val result = vehicles.myVehicles()

        assertTrue("expected Unauthorized, got ${result.exceptionOrNull()}", result.exceptionOrNull() is ApiError.Unauthorized)
        assertEquals(Session(serverUrl, "a1", ISSUED_AT, null, ISSUED_AT + 900), sessions.state.value)

        val later = vehicles.myVehicles()

        assertTrue(later.exceptionOrNull() is ApiError.Unauthorized)
        assertEquals("nothing is left to refresh with", 1, recorded().refreshes().size)
    }

    @Test fun `a refresh that can't be reached fails the call as a network error and keeps both tokens`() =
        assertFailsAsNetworkErrorKeepingTokens(MockResponse.Builder().onResponseStart(SocketEffect.CloseSocket()).build())

    @Test fun `a refresh the server fails fails the call as a network error and keeps both tokens`() =
        assertFailsAsNetworkErrorKeepingTokens(MockResponse.Builder().code(500).body("""{"error":"internal server error"}""").build())

    @Test fun `a rate-limited refresh fails the call as a network error and keeps both tokens`() =
        assertFailsAsNetworkErrorKeepingTokens(MockResponse.Builder().code(429).body("""{"error":"too many attempts"}""").build())

    // Called directly: through OkHttp, any exception the authenticator throws reaches the caller as
    // an IOException, so only a direct call shows it is one. On a phone, OkHttp also rethrows
    // anything else on its own thread, which ends the app.
    @Test fun `a 200 that is not a token pair fails as a network error and keeps both tokens`() {
        fake.refreshReply = { MockResponse.Builder().body("<html>Sign in to the Wi-Fi</html>").build() }
        val refresher = TokenRefresher(sessions, clock = { NOW }, cachedRefreshDueAt = { null }) { url ->
            ApiFactory { null }.createRefreshApi(url)
        }

        val failure = runCatching { refresher.afterUnauthorized("a1") }.exceptionOrNull()

        assertTrue("expected an IOException, got $failure", failure is IOException)
        assertEquals(Session(serverUrl, "a1", ISSUED_AT, "r1", ISSUED_AT + 900), sessions.state.value)
    }

    private fun assertFailsAsNetworkErrorKeepingTokens(refreshReply: MockResponse) = runTest {
        fake.refreshReply = { refreshReply }

        val failure = runCatching { holder().api().myVehicles() }.exceptionOrNull()

        assertTrue("expected an IOException, got $failure", failure is IOException)
        assertEquals(Session(serverUrl, "a1", ISSUED_AT, "r1", ISSUED_AT + 900), sessions.state.value)
    }

    @Test fun `a retry that gets a 401 again is not refreshed a second time`() = runTest {
        fake.accepted = "a token the server never issued"

        val failure = runCatching { holder().api().myVehicles() }.exceptionOrNull()

        assertEquals(401, (failure as? HttpException)?.code())
        val requests = recorded()
        assertEquals(listOf("Bearer a1", null, "Bearer a2"), requests.map { it.headers["Authorization"] })
    }

    // A driver signing out at the end of a shift has often outlived the access token.
    @Test fun `logout with an expired token refreshes and logs out`() = runTest {
        val holder = holder()
        val auth = AuthRepository(sessions, FakeTripStateStore(), holder.apiFactory, TrackerApiProvider(holder::api), FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { NOW })

        val result = auth.logout()

        assertTrue("expected success, got ${result.exceptionOrNull()}", result.isSuccess)
        val requests = recorded()
        assertEquals(listOf("/api/v1/auth/logout", "/api/v1/auth/refresh", "/api/v1/auth/logout"), requests.map { it.target })
        assertEquals(listOf("Bearer a1", null, "Bearer a2"), requests.map { it.headers["Authorization"] })
    }

    @Test fun `a wrong password with a session stored sends no token and refreshes nothing`() = runTest {
        val holder = holder()
        holder.api() // seeds the cached copy with a1, the token AuthInterceptor would otherwise send
        val auth = AuthRepository(sessions, FakeTripStateStore(), holder.apiFactory, TrackerApiProvider(holder::api), FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { NOW })

        val result = auth.login(serverUrl, "d@example.com", "wrong")

        assertTrue(result.exceptionOrNull() is ApiError.Unauthorized)
        val login = recorded().single()
        assertEquals("/api/v1/auth/login", login.target)
        assertNull(login.headers["Authorization"])
        assertEquals("r1", sessions.state.value.refreshToken)
    }

    @Test fun `a refreshed pair that can't be saved drops the spent refresh token and still sends the request`() = runTest {
        val cryptor = FakeCryptor()
        val store = EncryptedSessionStore(newDataStore(), cryptor)
        store.saveLogin(serverUrl, "d@example.com", IssuedTokens("a1", "r1", ISSUED_AT + 900, ISSUED_AT))
        val holder = holder(store)
        cryptor.failEncrypt = true

        assertEquals(emptyList<VehicleDto>(), holder.api().myVehicles())

        val session = store.session.first()
        assertNull("r1 is spent and must never be presented again", session.refreshToken)
        assertEquals("a1", session.token)

        val later = runCatching { holder.api().myVehicles() }.exceptionOrNull()

        assertEquals(401, (later as? HttpException)?.code())
        val requests = recorded()
        assertEquals("Bearer a2", requests[2].headers["Authorization"])
        assertEquals(1, requests.refreshes().size)
    }

    @Test fun `a refreshed pair the disk can't take drops the spent refresh token and still sends the request`() = runTest {
        val diskFull = object : SessionStore by sessions {
            override suspend fun saveRefreshed(tokens: IssuedTokens, spentRefreshToken: String) { throw IOException("No space left on device") }
        }

        assertEquals(emptyList<VehicleDto>(), holder(diskFull).api().myVehicles())

        assertNull("r1 is spent and must never be presented again", sessions.state.value.refreshToken)
    }

    @Test fun `a sign-in that lands while a refresh is out keeps the new session`() = runTest {
        val store = EncryptedSessionStore(newDataStore(), FakeCryptor())
        store.saveLogin(serverUrl, "d@example.com", IssuedTokens("a1", "r1", ISSUED_AT + 900, ISSUED_AT))
        // The next driver signs in after the server has taken r1 and before its pair is saved.
        fake.refreshReply = {
            runBlocking { store.saveLogin(serverUrl, "next@example.com", IssuedTokens("b1", "rb1", NOW + 900, NOW)) }
            pair("a2", "r2")
        }

        holder(store).api().myVehicles()

        assertEquals(Session(serverUrl, "b1", NOW, "rb1", NOW + 900, "next@example.com"), store.session.first())
    }

    @Test fun `a sign-in that lands while a refused refresh is out keeps its refresh token`() = runTest {
        val store = EncryptedSessionStore(newDataStore(), FakeCryptor())
        store.saveLogin(serverUrl, "d@example.com", IssuedTokens("a1", "r1", ISSUED_AT + 900, ISSUED_AT))
        // The next driver signs in after the server has refused r1 and before r1 is dropped.
        fake.refreshReply = {
            runBlocking { store.saveLogin(serverUrl, "next@example.com", IssuedTokens("b1", "rb1", NOW + 900, NOW)) }
            unauthorized("invalid or expired refresh token")
        }

        runCatching { holder(store).api().myVehicles() }

        assertEquals(Session(serverUrl, "b1", NOW, "rb1", NOW + 900, "next@example.com"), store.session.first())
    }

    @Test fun `a refresh token that can't be dropped still lets the 401 through`() = runTest {
        fake.refreshReply = { unauthorized("invalid or expired refresh token") }
        val readOnly = object : SessionStore by sessions {
            override suspend fun dropRefreshToken(spent: String) { throw IOException("Read-only file system") }
        }

        val failure = runCatching { holder(readOnly).api().myVehicles() }.exceptionOrNull()

        assertEquals(401, (failure as? HttpException)?.code())
    }

    @Test fun `a token due a refresh is refreshed before the request, which never meets a 401`() = runTest {
        assertEquals(emptyList<VehicleDto>(), holder(now = DUE).api().myVehicles())

        val requests = recorded()
        assertEquals(listOf("/api/v1/auth/refresh", "/api/v1/vehicles"), requests.map { it.target })
        assertEquals("Bearer a2", requests[1].headers["Authorization"])
        assertEquals(Session(serverUrl, "a2", DUE, "r2", DUE + 900), sessions.state.value)
    }

    @Test fun `a request with no refresh due does not read the store`() {
        val reads = AtomicInteger()
        val counting = object : SessionStore by sessions {
            override val session = sessions.state.onStart { reads.incrementAndGet() }
        }
        val refresher = TokenRefresher(counting, clock = { DUE - 1 }, cachedRefreshDueAt = { DUE }) { url ->
            ApiFactory { null }.createRefreshApi(url)
        }

        assertEquals("a1", refresher.beforeExpiry("a1"))
        assertEquals(0, reads.get())
    }

    @Test fun `a token a second short of due is sent as it is`() = runTest {
        fake.accepted = "a1"

        holder(now = DUE - 1).api().myVehicles()

        assertEquals(listOf("Bearer a1"), recorded().map { it.headers["Authorization"] })
    }

    @Test fun `an early refresh that can't get through still sends the request with the current token`() = runTest {
        fake.accepted = "a1"
        fake.refreshReply = { MockResponse.Builder().onResponseStart(SocketEffect.CloseSocket()).build() }

        assertEquals(emptyList<VehicleDto>(), holder(now = DUE).api().myVehicles())

        assertEquals("Bearer a1", recorded().last().headers["Authorization"])
        assertEquals(Session(serverUrl, "a1", ISSUED_AT, "r1", ISSUED_AT + 900), sessions.state.value)
    }

    // The token is dropped by the 401 that follows the access token's expiry, not here.
    @Test fun `an early refresh the server refuses still sends the request with the current token`() = runTest {
        fake.accepted = "a1"
        fake.refreshReply = { unauthorized("invalid or expired refresh token") }

        assertEquals(emptyList<VehicleDto>(), holder(now = DUE).api().myVehicles())

        assertEquals("Bearer a1", recorded().last().headers["Authorization"])
        assertEquals(Session(serverUrl, "a1", ISSUED_AT, "r1", ISSUED_AT + 900), sessions.state.value)
    }

    // #298: tried again on every report, a refused refresh token or a server that can't be reached
    // spends the per-IP refresh limit that drivers at a depot share.
    @Test fun `an early refresh the server refused is not tried again for a minute`() =
        assertEarlyRefreshHeldForAMinuteAfter(unauthorized("invalid or expired refresh token"))

    @Test fun `an early refresh that couldn't get through is not tried again for a minute`() =
        assertEarlyRefreshHeldForAMinuteAfter(MockResponse.Builder().onResponseStart(SocketEffect.CloseSocket()).build())

    private fun assertEarlyRefreshHeldForAMinuteAfter(failure: MockResponse) = runTest {
        var now = DUE
        val api = holder(clock = { now }).api()
        fake.accepted = "a1"
        fake.refreshReply = { failure }
        api.myVehicles()

        now = DUE + 59
        api.myVehicles()

        now = DUE + 60
        fake.accepted = "a2"
        fake.refreshReply = { pair("a2", "r2") }
        api.myVehicles()

        val requests = recorded()
        assertEquals(
            listOf("/api/v1/auth/refresh", "/api/v1/vehicles", "/api/v1/vehicles", "/api/v1/auth/refresh", "/api/v1/vehicles"),
            requests.map { it.target },
        )
        assertEquals(listOf("Bearer a1", "Bearer a1", "Bearer a2"), requests.filter { it.target == "/api/v1/vehicles" }.map { it.headers["Authorization"] })
        assertEquals(listOf("""{"refresh_token":"r1"}"""), requests.refreshes().drop(1).map { it.body!!.utf8() })
    }

    // Without a refresh after a 401 the request can't go at all.
    @Test fun `a 401 refreshes at once while early refreshes are held back`() = runTest {
        var now = DUE
        val api = holder(clock = { now }).api()
        fake.accepted = "a1"
        fake.refreshReply = { MockResponse.Builder().onResponseStart(SocketEffect.CloseSocket()).build() }
        api.myVehicles()

        now = DUE + 30
        fake.accepted = "a2"
        fake.refreshReply = { pair("a2", "r2") }
        assertEquals(emptyList<VehicleDto>(), api.myVehicles())

        val requests = recorded()
        assertEquals(
            listOf("/api/v1/auth/refresh", "/api/v1/vehicles", "/api/v1/vehicles", "/api/v1/auth/refresh", "/api/v1/vehicles"),
            requests.map { it.target },
        )
        assertEquals(listOf(null, "Bearer a1", "Bearer a1", null, "Bearer a2"), requests.map { it.headers["Authorization"] })
        assertEquals(Session(serverUrl, "a2", DUE + 30, "r2", DUE + 930), sessions.state.value)
    }

    @Test fun `a new sign-in is not held back by the driver before's failed early refresh`() = runTest {
        var now = DUE
        val api = holder(clock = { now }).api()
        fake.accepted = "a1"
        fake.refreshReply = { unauthorized("invalid or expired refresh token") }
        api.myVehicles()

        // A token that lives a minute is due halfway through, so this one is due within the hold.
        sessions.saveLogin(serverUrl, "next@example.com", IssuedTokens("b1", "rb1", DUE + 65, DUE + 5))
        now = DUE + 35
        fake.accepted = "b2"
        fake.refreshReply = { pair("b2", "rb2") }
        api.myVehicles()

        // Refreshed before the request, so it never meets the 401 a held-back refresh would.
        val (refresh, request) = recorded().drop(2)
        assertEquals("""{"refresh_token":"rb1"}""", refresh.body!!.utf8())
        assertEquals("/api/v1/vehicles", request.target)
        assertEquals("Bearer b2", request.headers["Authorization"])
    }

    @Test fun `a refresh that works ends the hold`() = runTest {
        var now = DUE
        val api = holder(clock = { now }).api()
        fake.accepted = "a1"
        fake.refreshReply = { MockResponse.Builder().onResponseStart(SocketEffect.CloseSocket()).build() }
        api.myVehicles()

        now = DUE + 10
        fake.accepted = "a2"
        fake.refreshReply = { pair("a2", "r2", expiresIn = 60) }
        api.myVehicles()

        // a2 is due now, and the hold would have run twenty seconds more.
        now = DUE + 40
        fake.accepted = "a3"
        fake.refreshReply = { pair("a3", "r3", expiresIn = 60) }
        api.myVehicles()

        val (refresh, request) = recorded().drop(5)
        assertEquals("""{"refresh_token":"r2"}""", refresh.body!!.utf8())
        assertEquals("/api/v1/vehicles", request.target)
        assertEquals("Bearer a3", request.headers["Authorization"])
    }

    @Test fun `a token due a refresh that another request has already refreshed is swapped without a refresh`() = runTest {
        val holder = holder(now = DUE)
        holder.api() // seeds the cached copy with a1, due now
        sessions.state.value = Session(serverUrl, "a2", DUE, "r2", DUE + 900)

        holder.api().myVehicles()

        val requests = recorded()
        assertEquals(listOf("Bearer a2"), requests.map { it.headers["Authorization"] })
        assertTrue(requests.refreshes().isEmpty())
    }

    @Test fun `a token saved after the app started is refreshed early too`() = runTest {
        sessions.state.value = Session(serverUrl, null, null)
        val holder = ApiHolder(sessions, CoroutineScope(Dispatchers.Unconfined).also { scopes += it }, clock = { DUE })
        sessions.state.value = Session(serverUrl, "a1", ISSUED_AT, "r1", ISSUED_AT + 900)

        holder.api().myVehicles()

        assertEquals(listOf("/api/v1/auth/refresh", "/api/v1/vehicles"), recorded().map { it.target })
    }

    @Test fun `a request right after a sign-in carries the token even before the cache hears of it`() = runTest {
        sessions.state.value = Session(serverUrl, null, null)
        val holder = holder()
        holder.api() // seeds the cached copy with no token, and it never hears of a later one
        sessions.saveLogin(serverUrl, "d@example.com", IssuedTokens("a2", "r2", NOW + 900, NOW))

        assertEquals(emptyList<VehicleDto>(), holder.api().myVehicles())

        assertEquals(listOf("Bearer a2"), recorded().map { it.headers["Authorization"] })
    }

    @Test fun `the store, not the cached copy, decides whether a refresh is due`() = runTest {
        fake.accepted = "a1"
        val holder = holder(now = DUE)
        holder.api() // seeds the cached copy, which says a refresh is due now
        sessions.state.value = sessions.state.value.copy(accessExpiresAtEpochSec = ISSUED_AT + 3600)

        holder.api().myVehicles()

        assertTrue(recorded().refreshes().isEmpty())
    }

    /** What the bus step ends up showing after its load, with the real client under it. */
    private fun busStepAfterItsLoad(): VehiclesUiState = runBlocking {
        Dispatchers.setMain(UnconfinedTestDispatcher())
        try {
            val holder = holder()
            val auth = AuthRepository(sessions, FakeTripStateStore(), holder.apiFactory, TrackerApiProvider(holder::api), FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { NOW })
            val vm = VehicleViewModel(VehicleRepository(TrackerApiProvider(holder::api), sessions), FakeVehiclePrefsStore(), auth)
            withTimeout(5_000) { vm.uiState.first { it !is VehiclesUiState.Loading } }
        } finally {
            Dispatchers.resetMain()
        }
    }

    @Test fun `a 401 the refresh can fix keeps the driver signed in`() {
        assertTrue(busStepAfterItsLoad() is VehiclesUiState.Loaded)

        assertEquals(Session(serverUrl, "a2", NOW, "r2", NOW + 900), sessions.state.value)
    }

    @Test fun `a refused refresh ends the session`() {
        fake.refreshReply = { unauthorized("invalid or expired refresh token") }

        assertEquals(VehiclesUiState.SessionEnded, busStepAfterItsLoad())

        assertEquals(Session(serverUrl, null, null), sessions.state.value)
    }

    @Test fun `a refresh the server can't do right now is not the end of the session`() {
        fake.refreshReply = { MockResponse.Builder().code(503).body("""{"error":"service unavailable"}""").build() }

        assertEquals(VehiclesUiState.Error, busStepAfterItsLoad())

        assertEquals(Session(serverUrl, "a1", ISSUED_AT, "r1", ISSUED_AT + 900), sessions.state.value)
    }

    /**
     * Answers like the server. The API takes only [accepted] and answers 401 to anything else, and
     * a logout it takes with 204. `/auth/refresh` answers with [refreshReply], except to a refresh token it has already
     * exchanged, which it refuses: the server takes that for a stolen token.
     */
    private class FakeServer : Dispatcher() {
        @Volatile var accepted = "a2"
        @Volatile var refreshReply: () -> MockResponse = { pair("a2", "r2") }
        @Volatile var onUnauthorized: () -> Unit = {}
        private val spent = ConcurrentHashMap.newKeySet<String>()

        override fun dispatch(request: RecordedRequest): MockResponse = when {
            request.target == "/api/v1/auth/refresh" -> {
                val presented = Json.parseToJsonElement(request.body!!.utf8())
                    .jsonObject.getValue("refresh_token").jsonPrimitive.content
                if (presented in spent) {
                    unauthorized("invalid or expired refresh token")
                } else {
                    refreshReply().also { if (it.handsOutTokens()) spent += presented }
                }
            }
            request.headers["Authorization"] != "Bearer $accepted" -> unauthorized("invalid or expired token").also { onUnauthorized() }
            request.target == "/api/v1/auth/logout" -> MockResponse.Builder().code(204).build()
            request.target == "/api/v1/locations/history" -> MockResponse.Builder().code(201).body("""{"saved":0,"invalid":0,"ignored":0}""").build()
            else -> MockResponse.Builder().body("[]").build()
        }

        private fun MockResponse.handsOutTokens() =
            status.contains(" 200 ") && onRequestStart == null && onResponseStart == null && onResponseBody == null
    }

    private companion object {
        val MARIA = jwtFor("7")
        val OMAR = jwtFor("8")

        const val ISSUED_AT = 1_785_886_200L
        const val NOW = ISSUED_AT + 600

        /** When a token issued at [ISSUED_AT] for 900 seconds is refreshed early: a minute before it expires. */
        const val DUE = ISSUED_AT + 840

        fun pair(access: String, refresh: String, expiresIn: Long = 900) = MockResponse.Builder().body(
            """{"token":"$access","access_token":"$access","refresh_token":"$refresh","expires_in":$expiresIn}""").build()

        fun unauthorized(error: String) = MockResponse.Builder().code(401).body("""{"error":"$error"}""").build()
    }
}
