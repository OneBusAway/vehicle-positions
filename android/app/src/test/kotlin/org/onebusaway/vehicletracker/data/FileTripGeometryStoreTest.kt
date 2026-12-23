package org.onebusaway.vehicletracker.data

import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.onebusaway.vehicletracker.engine.TripFixtures
import java.io.File
import java.io.IOException

/** [FileTripGeometryStore] against a real file in a temporary directory. */
class FileTripGeometryStoreTest {
    @get:Rule val tempFolder = TemporaryFolder()

    private val t1Trip = ActiveTrip(7L, "T1", "bus-1", "R1", "20260902", 100L)

    private fun storeIn(dir: File): FileTripGeometryStore = FileTripGeometryStore(File(dir, "active_trip_geometry.json"))

    @Test fun `a saved geometry reads back unchanged`() = runTest {
        val store = storeIn(tempFolder.newFolder())

        store.save(TripFixtures.t1)

        assertEquals(TripFixtures.t1, store.load())
    }

    @Test fun `nothing saved reads back as nothing`() = runTest {
        assertNull(storeIn(tempFolder.newFolder()).load())
    }

    @Test fun `clear removes the saved geometry`() = runTest {
        val store = storeIn(tempFolder.newFolder())
        store.save(TripFixtures.t1)

        store.clear()

        assertNull(store.load())
    }

    @Test fun `a save replaces the geometry before it`() = runTest {
        val store = storeIn(tempFolder.newFolder())
        store.save(TripFixtures.t1)

        store.save(TripFixtures.loop)

        assertEquals(TripFixtures.loop, store.load())
    }

    @Test fun `a save that fails leaves the geometry before it intact`() = runTest {
        val dir = tempFolder.newFolder()
        val store = storeIn(dir)
        store.save(TripFixtures.t1)
        // A directory where the temporary file goes makes the write fail before the rename.
        File(dir, "active_trip_geometry.json.tmp").mkdir()

        val failure = runCatching { store.save(TripFixtures.loop) }.exceptionOrNull()

        assertTrue("expected an IOException, was $failure", failure is IOException)
        assertEquals(TripFixtures.t1, store.load())
    }

    @Test fun `a file this build cannot read loads as nothing, not a crash`() = runTest {
        val dir = tempFolder.newFolder()
        File(dir, "active_trip_geometry.json").writeText("""{"tripId":"T1","shape":""")

        assertNull(storeIn(dir).load())
    }

    /** A trip in progress when the app is updated was stored by the build before, which wrote no colour. */
    @Test fun `a geometry stored before the route colour existed still loads`() = runTest {
        val dir = tempFolder.newFolder()
        val file = File(dir, "active_trip_geometry.json")
        storeIn(dir).save(TripFixtures.t1.copy(routeColor = "0077C0"))
        val stored = file.readText()
        require(""","routeColor":"0077C0"""" in stored) { "the fixture no longer writes the colour where this test strips it" }
        file.writeText(stored.replace(""","routeColor":"0077C0"""", ""))

        assertEquals(TripFixtures.t1, storeIn(dir).load())
    }

    /** The same for the trip bar's route name, text colour and headsign, which came after the colour, and for its long name. */
    @Test fun `a geometry stored before the route names and headsign existed still loads`() = runTest {
        val dir = tempFolder.newFolder()
        val file = File(dir, "active_trip_geometry.json")
        storeIn(dir).save(TripFixtures.t1.copy(routeShortName = "7", routeTextColor = "000000", headsign = "Downtown", routeLongName = "Loop"))
        val newFields = listOf(
            ""","routeShortName":"7"""", ""","routeTextColor":"000000"""", ""","headsign":"Downtown"""", ""","routeLongName":"Loop"""",
        )
        var stored = file.readText()
        for (field in newFields) {
            require(field in stored) { "the fixture no longer writes $field where this test strips it" }
            stored = stored.replace(field, "")
        }
        file.writeText(stored)

        assertEquals(TripFixtures.t1, storeIn(dir).load())
    }

    /** And for the mark on a shape drawn through the stops: a trip stored before it has a shape from the feed. */
    @Test fun `a geometry stored before shapes drawn through the stops were marked still loads`() = runTest {
        val dir = tempFolder.newFolder()
        val file = File(dir, "active_trip_geometry.json")
        storeIn(dir).save(TripFixtures.t1.copy(shapeFromStops = true))
        val stored = file.readText()
        require(""","shapeFromStops":true""" in stored) { "the fixture no longer writes the mark where this test strips it" }
        file.writeText(stored.replace(""","shapeFromStops":true""", ""))

        assertEquals(TripFixtures.t1, storeIn(dir).load())
    }

    /** And for the mark on a trip frequencies.txt runs: a trip stored before it was judged by its times. */
    @Test fun `a geometry stored before trips run from frequencies were marked still loads`() = runTest {
        val dir = tempFolder.newFolder()
        val file = File(dir, "active_trip_geometry.json")
        storeIn(dir).save(TripFixtures.t1.copy(fromFrequencies = true))
        val stored = file.readText()
        require(""","fromFrequencies":true""" in stored) { "the fixture no longer writes the mark where this test strips it" }
        file.writeText(stored.replace(""","fromFrequencies":true""", ""))

        assertEquals(TripFixtures.t1, storeIn(dir).load())
    }

    @Test fun `a geometry is loaded only for the trip it was saved for`() = runTest {
        val store = storeIn(tempFolder.newFolder())
        store.save(TripFixtures.t1)

        assertEquals(TripFixtures.t1, store.loadFor(t1Trip))
        // A file some earlier trip left behind, when this trip's own save failed.
        assertNull(store.loadFor(t1Trip.copy(gtfsTripId = "T4")))
        assertNull(store.loadFor(t1Trip.copy(startDate = "20260903")))
    }
}
