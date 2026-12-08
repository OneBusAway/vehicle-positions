package org.onebusaway.vehicletracker.service

import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.DataStoreTripStateStore
import org.onebusaway.vehicletracker.data.FailingDataStore
import org.onebusaway.vehicletracker.data.FakeTripStateStore
import java.io.IOException
import java.time.ZoneId

class ActiveTripOrAskDriverTest {
    private var asked = 0

    @Test fun `a stored trip is returned and asks nobody`() = runTest {
        val trip = ActiveTrip(7L, "T1", "bus-1", "5", "20261207", 100L)
        val store = FakeTripStateStore().apply { tripState.value = trip }

        assertEquals(trip, activeTripOrAskDriver(store) { asked++ })
        assertEquals(0, asked)
    }

    @Test fun `no stored trip returns null and asks nobody`() = runTest {
        assertNull(activeTripOrAskDriver(FakeTripStateStore()) { asked++ })
        assertEquals(0, asked)
    }

    @Test fun `an unreadable trip store asks the driver and returns null`() = runTest {
        val store = DataStoreTripStateStore(FailingDataStore(IOException("disk error")), ZoneId.of("UTC"))

        assertNull(activeTripOrAskDriver(store) { asked++ })
        assertEquals(1, asked)
    }

    @Test fun `any non-IO failure propagates and asks nobody`() = runTest {
        val store = DataStoreTripStateStore(FailingDataStore(IllegalStateException("bug")), ZoneId.of("UTC"))

        val thrown = runCatching { activeTripOrAskDriver(store) { asked++ } }.exceptionOrNull()

        assertTrue("expected IllegalStateException, got $thrown", thrown is IllegalStateException)
        assertEquals(0, asked)
    }
}
