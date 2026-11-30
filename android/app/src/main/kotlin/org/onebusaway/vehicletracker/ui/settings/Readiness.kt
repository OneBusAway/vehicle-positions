package org.onebusaway.vehicletracker.ui.settings

import androidx.compose.runtime.Immutable
import org.onebusaway.vehicletracker.data.ReportsWaiting
import org.onebusaway.vehicletracker.ui.permissions.Grants
import org.onebusaway.vehicletracker.ui.permissions.PermissionRow

/**
 * What the phone lets the app do right now: the checklist's grants, whether location is on for the whole phone,
 * whether the app's notifications are on, and the trip's notification channels turned off in the phone's settings, by
 * id. Android 8 to 12 have no permission to ask for notifications, so the checklist counts them as allowed there, but
 * a driver can still turn them off in the phone's settings, for the whole app or for one channel.
 */
internal data class PhoneAccess(
    val grants: Grants,
    val locationServicesOn: Boolean,
    val notificationsOn: Boolean,
    val tripChannelsOff: List<String> = emptyList(),
) {
    /** The trip channels only the phone's settings can turn back on: Android's prompt, or the app's switch, comes first. */
    val channelsToTurnOn: List<String>
        get() = if (grants.allows(PermissionRow.NOTIFICATIONS) && notificationsOn) tripChannelsOff else emptyList()

    fun allows(row: PermissionRow): Boolean = when (row) {
        PermissionRow.LOCATION_SERVICES -> locationServicesOn
        PermissionRow.NOTIFICATIONS -> grants.allows(row) && notificationsOn && tripChannelsOff.isEmpty()
        else -> grants.allows(row)
    }
}

/** What Settings says about this phone reporting a trip. */
internal sealed interface ReadinessState {
    /** No location at all for the app, which stops a trip. */
    data object LocationRefused : ReadinessState

    /** Location is off for the whole phone, which stops a trip. */
    data object LocationOff : ReadinessState

    /** A trip can start. [toFix] are the checks it can do without, in the checklist's order. */
    data class Ready(val toFix: List<PermissionRow>, val waiting: ReportsWaiting?) : ReadinessState
}

/** How a check's stop is drawn on the line. */
internal enum class StopState { ALLOWED, MISSING, BEYOND }

/**
 * The header of Settings: what it says, and the line under it. The line has a stop for each of the checklist's rows, in
 * its order, between the phone and the riders.
 */
@Immutable
internal data class Readiness(val state: ReadinessState, val stops: List<StopState>) {
    val canReport: Boolean get() = state is ReadinessState.Ready

    /**
     * Where the vehicle stands: 0 before the first stop, n on the nth, and one past the last stop by the riders. It gets
     * past a check a trip can do without, and waits on the stop before one it can't.
     */
    val vehicleAt: Int
        get() = when (state) {
            ReadinessState.LocationRefused -> PermissionRow.LOCATION.ordinal
            ReadinessState.LocationOff -> PermissionRow.LOCATION_SERVICES.ordinal
            is ReadinessState.Ready -> stops.size + 1
        }
}

/**
 * What stops a trip is what stops the checklist: no location for the app, or none on the phone. Approximate location
 * does not, so it is one more thing to fix.
 */
internal fun readiness(access: PhoneAccess, waiting: ReportsWaiting?): Readiness {
    val missing = PermissionRow.entries.filterNot(access::allows)
    val state = when {
        PermissionRow.LOCATION in missing -> ReadinessState.LocationRefused
        PermissionRow.LOCATION_SERVICES in missing -> ReadinessState.LocationOff
        else -> ReadinessState.Ready(missing, waiting)
    }
    val stops = PermissionRow.entries.map { row ->
        when {
            row !in missing -> StopState.ALLOWED
            // Android gives these only with location, so there is nothing to fix there yet.
            state == ReadinessState.LocationRefused && (row == PermissionRow.PRECISE || row == PermissionRow.BACKGROUND) -> StopState.BEYOND
            else -> StopState.MISSING
        }
    }
    return Readiness(state, stops)
}
