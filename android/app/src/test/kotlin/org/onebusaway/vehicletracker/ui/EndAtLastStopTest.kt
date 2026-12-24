package org.onebusaway.vehicletracker.ui

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.FakeMapFileSource
import org.onebusaway.vehicletracker.data.FakeOfflineFixQueue
import org.onebusaway.vehicletracker.data.FakeTripGeometryStore
import org.onebusaway.vehicletracker.data.FakeTripStateStore
import org.onebusaway.vehicletracker.data.FakeVehiclePrefsStore
import org.onebusaway.vehicletracker.data.TrackingRepository
import org.onebusaway.vehicletracker.data.TrackingState
import org.onebusaway.vehicletracker.data.TripMark
import org.onebusaway.vehicletracker.data.TripRepository
import org.onebusaway.vehicletracker.data.WaitingReports
import org.onebusaway.vehicletracker.data.api.ApiFactory
import org.onebusaway.vehicletracker.data.api.TrackerApiProvider
import org.onebusaway.vehicletracker.data.signedInAs
import org.onebusaway.vehicletracker.engine.TripFixtures
import org.onebusaway.vehicletracker.service.ServiceController
import org.onebusaway.vehicletracker.ui.routes.RouteBadgeModel
import org.onebusaway.vehicletracker.ui.tracking.FinishedRun
import org.onebusaway.vehicletracker.ui.tracking.TrackingUiState
import org.onebusaway.vehicletracker.ui.tracking.TrackingViewModel
import org.onebusaway.vehicletracker.ui.tracking.TripEnder

/** When Tracking asks to end a trip at its last stop, and the run it hands on once the trip has ended. */
class EndAtLastStopTest {
    private val dispatcher = StandardTestDispatcher()
    private val server = MockWebServer()
    private val tracking = TrackingRepository()
    private val trips = FakeTripStateStore()
    private val t1 = TripFixtures.t1.copy(routeShortName = "7", routeLongName = "Rainier Beach", routeColor = "FDB71A", routeTextColor = "000000")

    private val confirmed = MockResponse.Builder().body("""{"status":"trip ended"}""").build()
    private val refused = MockResponse.Builder().code(500).body("""{"error":"internal error"}""").build()

    /** The run on Tracking, as the run list needs it. */
    private val driven = FinishedRun("bus-1", "R1", "T1", "20260902", RouteBadgeModel.of("7", "FDB71A", "000000", "Rainier Beach"))

    /** Forgets the trip's state as it stops, as the tracking service does. */
    private val service = object : ServiceController {
        override fun startTracking() = Unit
        override fun stopTracking() = tracking.update { TrackingState() }
        override fun askToResume() = Unit
    }

    @Before fun setUp() {
        Dispatchers.setMain(dispatcher)
        server.start()
        trips.tripState.value = ActiveTrip(7L, "T1", "bus-1", "R1", "20260902", 100L, driverId = "1")
        tracking.update { TrackingState(active = true, geometry = t1) }
    }

    @After fun tearDown() {
        server.close()
        Dispatchers.resetMain()
    }

    private fun trackingAs(driverId: String = "1"): TrackingViewModel {
        val sessions = signedInAs(driverId)
        val api = TrackerApiProvider { ApiFactory { "jwt" }.create(server.url("/").toString()) }
        val repository = TripRepository(api, trips, FakeVehiclePrefsStore(), sessions, clock = { 0L })
        val ender = TripEnder(repository, trips, FakeTripGeometryStore().apply { stored = t1 }, service, sessions)
        val vm = TrackingViewModel(tracking, trips, ender, FakeMapFileSource(), WaitingReports(FakeOfflineFixQueue(), sessions, clock = { 0L }))
        dispatcher.scheduler.advanceUntilIdle()
        return vm
    }

    private fun arrive() {
        tracking.update { it.copy(marks = it.marks + TripMark.REACHED_LAST_STOP) }
        dispatcher.scheduler.advanceUntilIdle()
    }

    /** The server answers on its own thread, so the end is waited for in real time. */
    private fun TrackingViewModel.await(what: String, condition: (TrackingUiState) -> Boolean): TrackingUiState {
        val deadline = System.nanoTime() + 5_000_000_000
        while (System.nanoTime() < deadline) {
            dispatcher.scheduler.advanceUntilIdle()
            if (condition(uiState.value)) return uiState.value
            Thread.sleep(5)
        }
        throw AssertionError("timed out waiting for $what")
    }

    @Test fun `asks at the last stop, until the driver keeps going, and again on the next trip`() = runTest(dispatcher) {
        val vm = trackingAs()
        assertFalse(vm.uiState.value.asksToEnd)
        arrive()
        assertTrue(vm.uiState.value.asksToEnd)

        vm.onKeepGoing()
        dispatcher.scheduler.advanceUntilIdle()
        assertFalse(vm.uiState.value.asksToEnd)
        assertFalse("nor when the screen is opened again", trackingAs().uiState.value.asksToEnd)

        tracking.update { TrackingState(active = true, geometry = t1) }
        arrive()
        assertTrue(vm.uiState.value.asksToEnd)
    }

    @Test fun `a trip ended at its last stop hands on its run, and is not asked about again`() = runTest(dispatcher) {
        server.enqueue(confirmed)
        val vm = trackingAs()
        arrive()

        vm.onEndTrip()
        dispatcher.scheduler.advanceUntilIdle()
        assertFalse("while the server is asked", vm.uiState.value.asksToEnd)
        val ended = vm.await("the end") { it.ended }

        assertEquals(driven, ended.finishedRun)
        vm.onNavigated()
        // The service can stop after the screen has gone on.
        arrive()
        assertFalse(vm.uiState.value.asksToEnd)
        assertNull(vm.uiState.value.finishedRun)
    }

    @Test fun `kept going, it still hands on its run`() = runTest(dispatcher) {
        server.enqueue(confirmed)
        val vm = trackingAs()
        arrive()
        vm.onKeepGoing()
        dispatcher.scheduler.advanceUntilIdle()

        vm.onEndTrip()

        assertEquals(driven, vm.await("the end") { it.ended }.finishedRun)
    }

    /** The tracking service as it starts again after Android closed the app: with the marks kept with the trip. */
    private fun restartedWith(vararg marks: TripMark) = tracking.update { TrackingState(active = true, geometry = t1, marks = marks.toSet()) }

    @Test fun `kept going before the app was closed, it is not asked about again`() = runTest(dispatcher) {
        tracking.update { TrackingState() }
        val vm = trackingAs()
        assertFalse("before the marks are read", vm.uiState.value.asksToEnd)

        restartedWith(TripMark.DRIVEN, TripMark.REACHED_LAST_STOP, TripMark.KEEP_GOING)
        dispatcher.scheduler.advanceUntilIdle()

        assertFalse(vm.uiState.value.asksToEnd)
    }

    @Test fun `at its last stop before the app was closed, it is asked about, and hands on its run`() = runTest(dispatcher) {
        server.enqueue(confirmed)
        restartedWith(TripMark.DRIVEN, TripMark.REACHED_LAST_STOP)
        val vm = trackingAs()
        assertTrue(vm.uiState.value.asksToEnd)

        vm.onEndTrip()

        assertEquals(driven, vm.await("the end") { it.ended }.finishedRun)
    }

    @Test fun `a trip ended before its last stop hands on none`() = runTest(dispatcher) {
        server.enqueue(confirmed)
        val vm = trackingAs()

        vm.onEndTrip()

        assertNull(vm.await("the end") { it.ended }.finishedRun)
    }

    @Test fun `another driver's trip hands on none, wherever it ended`() = runTest(dispatcher) {
        val vm = trackingAs(driverId = "2")
        arrive()

        vm.onEndTrip()

        val ended = vm.await("the end") { it.ended }
        assertTrue(ended.endedAnotherDriversTrip)
        assertNull(ended.finishedRun)
    }

    @Test fun `an end that fails asks again, and hands on the run once it is through`() = runTest(dispatcher) {
        server.enqueue(refused)
        server.enqueue(confirmed)
        val vm = trackingAs()
        arrive()

        vm.onEndTrip()
        val failed = vm.await("the failure") { it.endTripError }
        assertNull(failed.finishedRun)
        assertTrue("the card comes back with the dialog", failed.asksToEnd)

        vm.onEndTrip()
        assertEquals(driven, vm.await("the end") { it.ended }.finishedRun)
    }

    @Test fun `ended on this phone after a failure, it hands on the run too`() = runTest(dispatcher) {
        server.enqueue(refused)
        val vm = trackingAs()
        arrive()
        vm.onEndTrip()
        vm.await("the failure") { it.endTripError }

        vm.onEndTripLocally()

        assertEquals(driven, vm.await("the end") { it.ended }.finishedRun)
    }
}
