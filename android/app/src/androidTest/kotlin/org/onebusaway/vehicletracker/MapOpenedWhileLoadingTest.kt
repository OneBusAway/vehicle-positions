package org.onebusaway.vehicletracker

import android.os.Looper
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.SideEffect
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assume.assumeTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.maplibre.android.LibraryLoader
import org.maplibre.android.MapLibre
import org.onebusaway.vehicletracker.data.MapUp
import org.onebusaway.vehicletracker.data.map.MapFileState
import org.onebusaway.vehicletracker.engine.AdherenceThresholds
import org.onebusaway.vehicletracker.engine.GeoPoint
import org.onebusaway.vehicletracker.engine.TripGeometry
import org.onebusaway.vehicletracker.ui.map.RouteMap
import org.onebusaway.vehicletracker.ui.map.glEsVersion
import org.onebusaway.vehicletracker.ui.map.loadMapEngine
import org.onebusaway.vehicletracker.ui.map.supportsMap
import org.onebusaway.vehicletracker.ui.theme.AppTheme
import java.time.ZoneOffset
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlin.concurrent.thread

/**
 * Tracking opened while the map engine is still loading in the background. The engine loads once in a process, so this
 * has to run before any test that shows a map: the tests run in the order of their packages, and this one is in the
 * first.
 */
@RunWith(AndroidJUnit4::class)
class MapOpenedWhileLoadingTest {
    @get:Rule val compose = createAndroidComposeRule<ComponentActivity>()

    private val trip = TripGeometry(
        tripId = "T1",
        serviceDate = "20260701",
        timezone = ZoneOffset.UTC,
        shapePoints = listOf(GeoPoint(47.60, -122.33), GeoPoint(47.61, -122.33)),
        stops = emptyList(),
        thresholds = AdherenceThresholds(maxShapeDistanceM = 200.0, scheduleEarlyS = 1200, scheduleLateS = 5400),
    )

    @Test
    fun aMapOpenedWhileItsEngineLoadsComesUp() {
        val activity = compose.activity
        assumeTrue("the map needs OpenGL ES 3", supportsMap(activity.glEsVersion()))
        val library = MapLibre.getModuleProvider().createLibraryLoaderProvider().defaultLibraryLoader
        val main = Looper.getMainLooper().thread
        val loading = CountDownLatch(1)
        LibraryLoader.setLibraryLoader(object : LibraryLoader() {
            override fun load(name: String) {
                loading.countDown()
                // Until the map has got as far as it can without the engine.
                while (!main.isStuckOnTheEngine()) Thread.sleep(10)
                library.load(name)
            }
        })
        thread { loadMapEngine() }
        assumeTrue("an earlier test loaded the engine", loading.await(5, TimeUnit.SECONDS))

        val shown = CountDownLatch(1)
        activity.runOnUiThread {
            activity.setContent {
                AppTheme {
                    RouteMap(trip, null, MapFileState.None, 0, MapUp.HEADING, PaddingValues(0.dp), PaddingValues(0.dp), Modifier.fillMaxSize())
                }
                SideEffect { shown.countDown() }
            }
        }

        // Nothing frees a main thread stuck here, and every later test needs it, so this ends the run rather than hang it.
        if (!shown.await(30, TimeUnit.SECONDS)) {
            val stuck = AssertionError("the map and its engine wait for each other").apply { stackTrace = main.stackTrace }
            thread { throw stuck }.join()
        }
    }

    /** Blocked is not enough: before the map is made, the main thread can be blocked for a moment by something else. */
    private fun Thread.isStuckOnTheEngine() = state == Thread.State.BLOCKED &&
        stackTrace.any { it.className == LibraryLoader::class.java.name || it.methodName == ::loadMapEngine.name }
}
