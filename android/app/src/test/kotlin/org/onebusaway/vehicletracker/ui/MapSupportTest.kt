package org.onebusaway.vehicletracker.ui

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.maplibre.android.LibraryLoader
import org.onebusaway.vehicletracker.ui.map.loadMapEngine
import org.onebusaway.vehicletracker.ui.map.supportsMap

class MapSupportTest {
    @Test fun `OpenGL ES 2 cannot draw the map`() {
        assertFalse(supportsMap(0x20000))
        assertFalse("ES 2 with a minor version", supportsMap(0x2FFFF))
        assertFalse("no OpenGL ES reported", supportsMap(0))
    }

    @Test fun `OpenGL ES 3 and later can`() {
        assertTrue(supportsMap(0x30000))
        assertTrue(supportsMap(0x30002))
    }

    @Test fun `an engine that fails to load is loaded again only by the map`() {
        var loads = 0
        LibraryLoader.setLibraryLoader(object : LibraryLoader() {
            override fun load(name: String) {
                loads++
                throw UnsatisfiedLinkError("no $name")
            }
        })

        loadMapEngine()
        loadMapEngine()
        assertEquals("not by another preload", 1, loads)

        // What MapLibre's own classes call as the map is made.
        LibraryLoader.load()
        assertEquals(2, loads)
    }
}
