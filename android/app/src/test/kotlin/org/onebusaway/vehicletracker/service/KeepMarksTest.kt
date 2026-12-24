package org.onebusaway.vehicletracker.service

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Test
import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.FakeTripStateStore
import org.onebusaway.vehicletracker.data.TrackingRepository
import org.onebusaway.vehicletracker.data.TrackingState
import org.onebusaway.vehicletracker.data.TripMark
import org.onebusaway.vehicletracker.data.TripMark.DRIVEN
import org.onebusaway.vehicletracker.data.TripMark.KEEP_GOING
import org.onebusaway.vehicletracker.data.TripMark.REACHED_LAST_STOP
import org.onebusaway.vehicletracker.data.TripStateStore
import java.io.IOException

@OptIn(ExperimentalCoroutinesApi::class)
class KeepMarksTest {
    private val tracking = TrackingRepository()
    private val trips = FakeTripStateStore().apply { tripState.value = ActiveTrip(7L, "T1", "bus-1", "5", "20261224", 100L) }

    /** Every write asked for, whether it works or not. */
    private val written = mutableListOf<TripMark>()

    private fun TestScope.keep(kept: Set<TripMark> = emptySet(), failing: TripMark? = null) {
        val store = object : TripStateStore by trips {
            override suspend fun addMark(tripDbId: Long, mark: TripMark) {
                written += mark
                if (mark == failing) throw IOException("the disk is full")
                trips.addMark(tripDbId, mark)
            }
        }
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { keepMarks(tracking.state, 7L, kept, store) }
    }

    private fun gain(mark: TripMark) = tracking.update { it.copy(marks = it.marks + mark) }

    @Test fun `each mark is written as it comes, and only once`() = runTest {
        keep()
        for (mark in listOf(DRIVEN, REACHED_LAST_STOP, KEEP_GOING)) {
            gain(mark)
            repeat(3) { tracking.update { it.copy(fixesSent = it.fixesSent + 1) } }
        }

        assertEquals(listOf(DRIVEN, REACHED_LAST_STOP, KEEP_GOING), written)
        assertEquals(setOf(DRIVEN, REACHED_LAST_STOP, KEEP_GOING), trips.marks(7L))
    }

    @Test fun `a resumed trip's marks are not written again`() = runTest {
        tracking.update { it.copy(marks = setOf(DRIVEN)) }
        keep(kept = setOf(DRIVEN))
        gain(REACHED_LAST_STOP)

        assertEquals(listOf(REACHED_LAST_STOP), written)
    }

    @Test fun `tracking that stops takes none away`() = runTest {
        keep()
        gain(DRIVEN)
        tracking.update { TrackingState() }

        assertEquals(setOf(DRIVEN), trips.marks(7L))
    }

    @Test fun `a mark that can't be written doesn't stop the next one`() = runTest {
        keep(failing = DRIVEN)
        gain(DRIVEN)
        gain(REACHED_LAST_STOP)

        assertEquals(listOf(DRIVEN, REACHED_LAST_STOP), written)
        assertEquals(setOf(REACHED_LAST_STOP), trips.marks(7L))
    }
}
