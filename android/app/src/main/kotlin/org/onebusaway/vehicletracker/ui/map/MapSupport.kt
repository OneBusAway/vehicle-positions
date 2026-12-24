package org.onebusaway.vehicletracker.ui.map

import org.maplibre.android.LibraryLoader

private const val OPENGL_ES_3_0 = 0x30000

/**
 * Whether this phone can draw the map. MapLibre needs OpenGL ES 3.0. [glEsVersion] is
 * `ConfigurationInfo.reqGlEsVersion`: the major version in the high 16 bits, the minor in the low.
 */
fun supportsMap(glEsVersion: Int): Boolean = glEsVersion >= OPENGL_ES_3_0

/**
 * One load, by whichever thread asks first; any other waits for it. As it loads, the library initialises MapLibre
 * classes that load it in turn, so a map made meanwhile would hold one of those classes and wait for the library, while
 * the library waits for the class.
 */
private val mapEngine by lazy {
    try {
        LibraryLoader.load()
    } catch (e: UnsatisfiedLinkError) {
        // Left for the map to report.
    }
}

/**
 * Loads MapLibre's native library, or waits for a load under way. Called ahead of the map, off the main thread, so
 * opening Tracking does not stall a frame for it: about 18 ms on a mid-range phone. The map calls it too, before it
 * touches anything else of MapLibre's. A library that fails to load here is loaded again, and the failure reported, as
 * the map is made.
 */
fun loadMapEngine() = mapEngine
