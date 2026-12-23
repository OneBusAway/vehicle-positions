package org.onebusaway.vehicletracker.ui

import androidx.compose.ui.test.junit4.v2.createComposeRule
import androidx.navigation.NavHostController
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.rememberNavController
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.onebusaway.vehicletracker.ui.routes.RouteBadgeModel
import org.onebusaway.vehicletracker.ui.tracking.FinishedRun

private const val TRACKING = "tracking"

/** On from Tracking after a trip, on AppNav's routes with stand-ins for the screens. */
@RunWith(AndroidJUnit4::class)
class NextTripNavTest {
    @get:Rule val compose = createComposeRule()

    private lateinit var navController: NavHostController

    @Before fun onTracking() {
        compose.setContent {
            navController = rememberNavController()
            NavHost(navController, startDestination = TRACKING) {
                composable(TRACKING) {}
                composable(ROUTE_VEHICLES) {}
                composable(ROUTE_VEHICLES_CHOSEN) {}
                composable(ROUTE_ROUTES) {}
                composable(ROUTE_RUNS) {}
            }
        }
        compose.waitForIdle()
    }

    private fun assertOn(route: String, vararg args: Pair<String, String>) = compose.runOnIdle {
        val entry = checkNotNull(navController.currentBackStackEntry)
        assertEquals(route, entry.destination.route)
        for ((name, value) in args) assertEquals(name, value, entry.arguments?.getString(name))
    }

    private fun back() {
        compose.runOnIdle { assertTrue(navController.popBackStack()) }
        compose.waitForIdle()
    }

    @Test
    fun afterAFinishedRun_theRunStepOpens_withTheRouteAndVehicleStepsBehindIt() {
        // Ids and names a feed can have, with every character a route would read as its own.
        val badge = RouteBadgeModel.of("7 & 8", "FDB71A", "000000", "Rainier Beach / Mount Baker?")
        val finished = FinishedRun("bus 1/2", "R#1", "T1?x=100%", "20260922", badge)

        compose.runOnIdle { navController.toNextTrip(finished) }
        compose.waitForIdle()

        assertOn(
            ROUTE_RUNS,
            ARG_VEHICLE_ID to "bus 1/2",
            ARG_ROUTE_ID to "R#1",
            ARG_FINISHED_RUN_ID to "T1?x=100%",
            ARG_FINISHED_RUN_DAY to "20260922",
            ARG_ROUTE_NAME to "7 & 8",
            ARG_ROUTE_LONG_NAME to "Rainier Beach / Mount Baker?",
            ARG_ROUTE_COLOR to "FDB71A",
            ARG_ROUTE_TEXT_COLOR to "000000",
        )
        back()
        assertOn(ROUTE_ROUTES, ARG_VEHICLE_ID to "bus 1/2")
        back()
        // The step that stays with one vehicle on it. The other would skip on to the route step again.
        assertOn(ROUTE_VEHICLES_CHOSEN)
        compose.runOnIdle { assertNull("Tracking is not behind it", navController.previousBackStackEntry) }
    }

    @Test
    fun aRouteWithNoColour_hasNoneOnTheRunStepEither() {
        compose.runOnIdle { navController.toNextTrip(FinishedRun("4317", "R1", "T1", "20260922", RouteBadgeModel("7", null, null))) }
        compose.waitForIdle()

        assertOn(ROUTE_RUNS, ARG_ROUTE_COLOR to "", ARG_ROUTE_TEXT_COLOR to "", ARG_ROUTE_LONG_NAME to "")
    }

    @Test
    fun afterAnyOtherTrip_theVehicleStepOpens() {
        compose.runOnIdle { navController.toNextTrip(null) }
        compose.waitForIdle()

        assertOn(ROUTE_VEHICLES)
        compose.runOnIdle { assertFalse(navController.popBackStack()) }
    }
}
