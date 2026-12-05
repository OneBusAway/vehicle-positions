package org.onebusaway.vehicletracker.ui.map

import android.content.Context
import android.content.ContextWrapper
import android.content.res.Configuration
import android.content.res.Resources
import android.view.View
import android.view.ViewGroup
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assume.assumeTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.maplibre.android.maps.MapView
import org.onebusaway.vehicletracker.R
import org.onebusaway.vehicletracker.data.MapUp
import org.onebusaway.vehicletracker.data.map.MapFileState
import org.onebusaway.vehicletracker.engine.AdherenceThresholds
import org.onebusaway.vehicletracker.engine.GeoPoint
import org.onebusaway.vehicletracker.engine.TripGeometry
import org.onebusaway.vehicletracker.ui.theme.AppTheme
import java.time.ZoneOffset
import java.util.Locale

/**
 * TalkBack's description of the Tracking map is the app's, in the app's language. MapLibre's own ("Showing a Map
 * created with MapLibre...") is English in Arabic, Amharic, Hindi, Swahili and most of the app's other languages.
 */
@RunWith(AndroidJUnit4::class)
class RouteMapDescriptionTest {
    @get:Rule val compose = createAndroidComposeRule<ComponentActivity>()

    private val trip = TripGeometry(
        tripId = "T1",
        serviceDate = "20260701",
        timezone = ZoneOffset.UTC,
        shapePoints = listOf(GeoPoint(47.60, -122.33), GeoPoint(47.61, -122.33)),
        stops = emptyList(),
        thresholds = AdherenceThresholds(maxShapeDistanceM = 200.0, scheduleEarlyS = 1200, scheduleLateS = 5400),
    )

    /** The activity, with its strings in [language]. */
    private fun inLanguage(language: String): Context {
        val activity = compose.activity
        val configuration = Configuration(activity.resources.configuration).apply { setLocale(Locale.forLanguageTag(language)) }
        val localized = activity.createConfigurationContext(configuration).resources
        return object : ContextWrapper(activity) {
            override fun getResources(): Resources = localized
        }
    }

    private fun mapsIn(view: View): List<MapView> = when (view) {
        is MapView -> listOf(view)
        is ViewGroup -> (0 until view.childCount).flatMap { mapsIn(view.getChildAt(it)) }
        else -> emptyList()
    }

    @Test
    fun theMapIsDescribedInTheAppsLanguage() {
        assumeTrue("the map needs OpenGL ES 3", supportsMap(compose.activity.glEsVersion()))
        val arabic = inLanguage("ar")
        compose.setContent {
            CompositionLocalProvider(LocalContext provides arabic) {
                AppTheme {
                    RouteMap(trip, null, MapFileState.None, 0, MapUp.HEADING, PaddingValues(0.dp), PaddingValues(0.dp), Modifier.fillMaxSize())
                }
            }
        }

        val map = compose.runOnIdle { mapsIn(compose.activity.window.decorView).single() }

        assertEquals(arabic.getString(R.string.tracking_map_description), map.contentDescription)
    }
}
