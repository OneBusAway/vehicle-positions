package org.onebusaway.vehicletracker.ui

import androidx.compose.animation.core.Animatable
import androidx.compose.runtime.MonotonicFrameClock
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestCoroutineScheduler
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.onebusaway.vehicletracker.ui.permissions.settleAfterTick

/** How far a row on Permission check and the setup checklist is pushed down as it ticks. */
class RowTickTest {
    /** A frame every 16 ms of the test's clock, as a screen draws them. */
    private class Frames(private val clock: TestCoroutineScheduler) : MonotonicFrameClock {
        override suspend fun <R> withFrameNanos(onFrame: (frameTimeNanos: Long) -> R): R {
            delay(16)
            return onFrame(clock.currentTime * 1_000_000)
        }
    }

    @Test fun `a tick pushes the row down and settles it back in place`() = runTest {
        val dip = Animatable(0f)
        launch(Frames(testScheduler)) { dip.settleAfterTick() }

        advanceTimeBy(48)
        runCurrent()
        assertTrue("pushed down mid-spring: ${dip.value} dp", dip.value > 1f)
        advanceUntilIdle()
        assertEquals(0f, dip.value)
    }

    // The row stops being allowed mid-spring, so the tick is cancelled. It never ticks again, and left where the spring
    // had it, it would stay a little lower than the rows around it.
    @Test fun `a tick cut short puts the row back in place`() = runTest {
        val dip = Animatable(0f)
        val tick = launch(Frames(testScheduler)) { dip.settleAfterTick() }
        advanceTimeBy(48)
        runCurrent()
        assertTrue("pushed down mid-spring: ${dip.value} dp", dip.value > 1f)

        tick.cancelAndJoin()

        assertEquals(0f, dip.value)
    }
}
