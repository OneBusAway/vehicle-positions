package org.onebusaway.vehicletracker.ui

import androidx.navigation.navOptions
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.onebusaway.vehicletracker.data.api.VehicleDto
import org.onebusaway.vehicletracker.ui.vehicles.VehiclesUiState
import org.onebusaway.vehicletracker.ui.vehicles.drawnForStartup

class AppNavTest {
    @Test fun `the one-bus skip takes the bus step off the back stack`() {
        val options = navOptions(skipBusStep)
        assertEquals("vehicles", options.popUpToRoute)
        assertTrue("the bus step itself goes too, so Back leaves the flow", options.isPopUpToInclusive())
    }

    @Test fun `the vehicle step the app opened skips, and the one the driver asked for doesn't`() {
        assertTrue(
            "opened by itself, after sign-in or a trip",
            skipsOnlyVehicle(ROUTE_VEHICLES, onTop = true),
        )
        assertFalse(
            "opened by Change vehicle, so it shows the one vehicle",
            skipsOnlyVehicle(ROUTE_VEHICLES_CHOSEN, onTop = true),
        )
        assertFalse(skipsOnlyVehicle(null, onTop = true))
    }

    @Test fun `a vehicle step that skips its one vehicle leaves startup timing to the route step`() {
        val one = VehiclesUiState.Loaded(listOf(VehicleDto("bus-1", "Bus 1")), query = "", groups = emptyList())
        assertFalse("the route step is what the driver sees, and its routes are still loading", one.drawnForStartup(skipsOnlyVehicle = true))
        assertTrue("the picker stays and shows the one vehicle", one.drawnForStartup(skipsOnlyVehicle = false))

        val two = one.copy(vehicles = one.vehicles + VehicleDto("bus-2", "Bus 2"))
        assertTrue(two.drawnForStartup(skipsOnlyVehicle = true))
        assertFalse(VehiclesUiState.Loading.drawnForStartup(skipsOnlyVehicle = false))
        assertTrue("a failure is what the driver sees", VehiclesUiState.Error.drawnForStartup(skipsOnlyVehicle = true))
    }

    @Test fun `the vehicle step doesn't skip while Settings is over it`() {
        assertFalse("the skip would close Settings, or start a trip for a driver signing out", skipsOnlyVehicle(ROUTE_VEHICLES, onTop = false))
    }

    @Test fun `leaving for Sign in clears the whole flow`() {
        val options = navOptions(toSignIn)
        assertEquals(0, options.popUpToId)
        assertTrue("the first step goes too, so Back closes the app rather than reopening a picker", options.isPopUpToInclusive())
    }
}
