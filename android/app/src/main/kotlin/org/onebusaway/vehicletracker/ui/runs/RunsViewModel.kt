package org.onebusaway.vehicletracker.ui.runs

import androidx.lifecycle.SavedStateHandle
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.launch
import org.onebusaway.vehicletracker.data.ApiError
import org.onebusaway.vehicletracker.data.AppLog
import org.onebusaway.vehicletracker.data.AuthRepository
import org.onebusaway.vehicletracker.data.CatalogRepository
import org.onebusaway.vehicletracker.data.TripGeometryStore
import org.onebusaway.vehicletracker.data.TripRepository
import org.onebusaway.vehicletracker.data.recordLocally
import org.onebusaway.vehicletracker.di.EpochSecondsClock
import org.onebusaway.vehicletracker.engine.AdherenceEvaluator
import org.onebusaway.vehicletracker.service.ServiceController
import org.onebusaway.vehicletracker.ui.ARG_FINISHED_RUN_DAY
import org.onebusaway.vehicletracker.ui.ARG_FINISHED_RUN_ID
import org.onebusaway.vehicletracker.ui.ARG_ROUTE_COLOR
import org.onebusaway.vehicletracker.ui.ARG_ROUTE_ID
import org.onebusaway.vehicletracker.ui.ARG_ROUTE_LONG_NAME
import org.onebusaway.vehicletracker.ui.ARG_ROUTE_NAME
import org.onebusaway.vehicletracker.ui.ARG_ROUTE_TEXT_COLOR
import org.onebusaway.vehicletracker.ui.ARG_VEHICLE_ID
import org.onebusaway.vehicletracker.ui.routes.RouteBadgeModel
import java.time.Instant
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle
import java.util.Locale
import javax.inject.Inject

private const val TAG = "RunsViewModel"
private const val SECONDS_PER_MINUTE = 60
private const val MILLIS_PER_SECOND = 1000L

/** Why a run could not be started, in the terms the driver is shown. */
enum class TripError {
    NOT_ASSIGNED, TRIP_ACTIVE, VEHICLE_BUSY, VEHICLE_INACTIVE, PREVIOUS_TRIP_NOT_ENDED, NETWORK, NO_GEOMETRY, TRIP_NOT_ACTIVE, OTHER,
}

fun Throwable.toTripError(): TripError = when {
    this is ApiError.NotAssigned -> TripError.NOT_ASSIGNED
    this is ApiError.TripAlreadyActive -> TripError.TRIP_ACTIVE
    this is ApiError.VehicleBusy -> TripError.VEHICLE_BUSY
    this is ApiError.VehicleInactive -> TripError.VEHICLE_INACTIVE
    this is ApiError.PreviousTripNotEnded -> TripError.PREVIOUS_TRIP_NOT_ENDED
    this is ApiError.TripNotActiveToday -> TripError.TRIP_NOT_ACTIVE
    this is ApiError.Other && msg == "network" -> TripError.NETWORK
    else -> TripError.OTHER
}

/** How a start came out. A session the server has ended has no banner: the screen leaves for Sign in. */
private sealed interface StartOutcome {
    data object Started : StartOutcome
    data class Refused(val error: TripError) : StartOutcome
    data object SessionEnded : StartOutcome
}

private fun Throwable.toStartOutcome(): StartOutcome =
    if (this is ApiError.Unauthorized) StartOutcome.SessionEnded else StartOutcome.Refused(toTripError())

sealed interface RunsUiState {
    data object Loading : RunsUiState

    data class Loaded(
        val page: RunPage,
        /** [page]'s runs as departure boards, one per direction when they split into two. */
        val boards: List<Board>,
        /** The index of the board the screen opens on. */
        val startBoard: Int,
        /** The run a start is in flight for, or null. */
        val startingRunId: String?,
        val error: TripError?,
        /** The trip has started and reports, and the screen goes on to Tracking. */
        val started: Boolean = false,
    ) : RunsUiState {
        val starting: Boolean get() = startingRunId != null
    }

    data object Error : RunsUiState

    /** The server has ended the session and the tokens are gone, so the screen opens Sign in. */
    data object SessionEnded : RunsUiState
}

@HiltViewModel
class RunsViewModel @Inject constructor(
    savedStateHandle: SavedStateHandle,
    private val catalogRepository: CatalogRepository,
    private val tripRepository: TripRepository,
    private val tripGeometryStore: TripGeometryStore,
    private val serviceController: ServiceController,
    private val authRepository: AuthRepository,
    @param:EpochSecondsClock private val clock: () -> Long,
) : ViewModel() {
    // Read here rather than handed in by the screen, so a rotation reuses the ViewModel and its
    // already-loaded runs instead of refetching them. The nav graph guarantees both are present.
    /** The bus the run would start on, which a refusal names. */
    val vehicleId: String = checkNotNull(savedStateHandle[ARG_VEHICLE_ID]) { "no $ARG_VEHICLE_ID argument" }
    private val routeId: String = checkNotNull(savedStateHandle[ARG_ROUTE_ID]) { "no $ARG_ROUTE_ID argument" }

    /** The route's badge, handed over by the route step: the runs reply names only the route's id. */
    val route: RouteBadgeModel = RouteBadgeModel.of(
        shortName = savedStateHandle[ARG_ROUTE_NAME] ?: "",
        color = savedStateHandle[ARG_ROUTE_COLOR] ?: "",
        textColor = savedStateHandle[ARG_ROUTE_TEXT_COLOR] ?: "",
        longName = savedStateHandle[ARG_ROUTE_LONG_NAME] ?: "",
    )

    // The run the driver has just finished, when this step opened after its last stop, and the service day it ran on.
    private val finishedRunId: String? = savedStateHandle[ARG_FINISHED_RUN_ID]
    private val finishedRunDay: String? = savedStateHandle[ARG_FINISHED_RUN_DAY]

    /**
     * The app's language, which the board writes each run's start time in. The screen sets it, as the ViewModel
     * outlives the screen a change of language rebuilds.
     */
    private val locale = MutableStateFlow(Locale.getDefault())

    /** null while a load is in flight; otherwise the outcome of the last one. */
    private val loadResult = MutableStateFlow<Result<RunPage>?>(null)

    /** The time the boards are built for: set by each load, and moved on each minute while the step is on screen. */
    private val now = MutableStateFlow(Instant.ofEpochSecond(clock()))
    private var ticking: Job? = null

    private val startingRun = MutableStateFlow<String?>(null)
    private val startError = MutableStateFlow<TripError?>(null)
    private val sessionEnded = MutableStateFlow(false)
    private val tripStarted = MutableStateFlow(false)

    /** The server has started the trip but Android would not start its reports, which start once this step is back. */
    private var reportsWaiting = false

    /**
     * A run confirmed before the runs had loaded: the checklist, back after Android closed the app while one of its
     * settings pages was open, can say the run is ready before this step has loaded its runs again. It starts once they
     * have, if the run is still on the list; a failed load, or a list without it, drops it, and the board shows what it
     * shows then.
     */
    private var startOnceLoaded: ConfirmedRun? = null

    private data class ConfirmedRun(val id: String, val serviceDate: String)

    private val boards = combine(loadResult, now, locale) { result, now, locale ->
        val timeFormat = DateTimeFormatter.ofLocalizedTime(FormatStyle.SHORT).withLocale(locale)
        result?.mapCatching { page -> page to departureBoardsOf(page, now, timeFormat, finishedRunOn(page)) }
    }

    /** The run just finished, which the board tags the one after. Its id is on every service day's runs, so the day counts. */
    private fun finishedRunOn(page: RunPage): TripRun? =
        if (page.serviceDate == finishedRunDay) page.runs.firstOrNull { it.id == finishedRunId } else null

    /** Writes the run times in [locale], the app's language. */
    fun showIn(locale: Locale) {
        this.locale.value = locale
    }

    val uiState: StateFlow<RunsUiState> = combine(
        sessionEnded,
        boards,
        startingRun,
        startError,
        tripStarted,
    ) { ended, result, startingRunId, error, started ->
        when {
            ended -> RunsUiState.SessionEnded
            result == null -> RunsUiState.Loading
            result.isSuccess -> {
                val (page, boards) = result.getOrThrow()
                RunsUiState.Loaded(
                    page = page,
                    boards = boards.boards,
                    startBoard = boards.start,
                    startingRunId = startingRunId,
                    error = error,
                    started = started,
                )
            }
            else -> RunsUiState.Error
        }
    }.stateIn(viewModelScope, SharingStarted.Eagerly, RunsUiState.Loading)

    init {
        load()
    }

    fun retry() = load()

    /**
     * Runs go by while the driver looks at the board, so while this step is on screen its boards are built again at
     * each new minute: which runs are dimmed as gone, where the Now line sits, and which run is tagged Now or Next.
     */
    fun onScreenVisible(visible: Boolean) {
        ticking?.cancel()
        ticking = if (visible) viewModelScope.launch { tickEachMinute() } else null
        if (visible && reportsWaiting) startReporting()
    }

    private suspend fun tickEachMinute() {
        while (true) {
            now.value = Instant.ofEpochSecond(clock())
            delay((SECONDS_PER_MINUTE - clock() % SECONDS_PER_MINUTE) * MILLIS_PER_SECOND)
        }
    }

    private fun load() {
        loadResult.value = null
        // Whatever refused a start against the old list — a run gone out of service — is not
        // true of the new one.
        startError.value = null
        viewModelScope.launch {
            // mapCatching: a zone or a schedule time this platform cannot read is a bad reply,
            // not a crash — the screen offers a retry as it would for any other failed load.
            val result = catalogRepository.trips(routeId).mapCatching { it.toRunPage() }
            if (result.exceptionOrNull() is ApiError.Unauthorized) endSession()
            now.value = Instant.ofEpochSecond(clock())
            loadResult.value = result
            val confirmed = startOnceLoaded ?: return@launch
            startOnceLoaded = null
            val page = result.getOrNull() ?: return@launch
            startIfStillListed(confirmed, page)
        }
    }

    /**
     * The client has already tried a refresh. The tokens go before the state changes, so nothing can read a dead one
     * once the session shows as ended.
     */
    private suspend fun endSession() {
        authRepository.endSessionLocally()
        sessionEnded.value = true
    }

    /**
     * Starts [runId] on the route the catalog listed it under, on the service date the catalog
     * dated the list — the three things the feed's `TripDescriptor` ends up carrying.
     *
     * Ends in [RunsUiState.Loaded.started] rather than calling the screen back: the server can answer after a rotation,
     * and the screen that asked is gone by then. The one showing then is the one to go on. Asked for while the runs
     * load, it waits for them ([startOnceLoaded]).
     */
    fun onStartRun(runId: String, serviceDate: String) {
        // A second tap on a list whose rows are still enabled would come back 409.
        if (startingRun.value != null) return
        val confirmed = ConfirmedRun(runId, serviceDate)
        val result = loadResult.value
        if (result == null) {
            startOnceLoaded = confirmed
            return
        }
        val page = result.getOrNull() ?: return
        startIfStillListed(confirmed, page)
    }

    private fun startIfStillListed(confirmed: ConfirmedRun, page: RunPage) {
        if (page.serviceDate == confirmed.serviceDate && page.runs.any { it.id == confirmed.id }) {
            start(confirmed.id, confirmed.serviceDate)
        }
    }

    private fun start(runId: String, serviceDate: String) {
        startingRun.value = runId
        startError.value = null
        viewModelScope.launch {
            when (val outcome = startRun(runId, serviceDate)) {
                StartOutcome.Started -> startReporting()
                is StartOutcome.Refused -> {
                    startingRun.value = null
                    startError.value = outcome.error
                }
                StartOutcome.SessionEnded -> {
                    endSession()
                    startingRun.value = null
                }
            }
        }
    }

    /** The screen has gone on to Tracking, so one recreated later does not go on again. */
    fun onNavigated() {
        tripStarted.value = false
    }

    /**
     * Starts reporting the trip the server has started, and leaves for Tracking. The server can answer after the driver
     * has locked the phone, and from Android 12 Android refuses the tracking service once the app has left the front.
     * The trip is open on the server by then, so the run stays Starting, Reports paused asks the driver to open the
     * app, and the reports start once this step is back on screen.
     */
    private fun startReporting() {
        try {
            serviceController.startTrackingNewTrip()
        } catch (e: IllegalStateException) {
            // ForegroundServiceStartNotAllowedException, from Android 12, is one.
            AppLog.w(TAG, "Android refused to start the tracking service from the background", e)
            reportsWaiting = true
            serviceController.askToResume()
            return
        }
        reportsWaiting = false
        startingRun.value = null
        tripStarted.value = true
    }

    /**
     * Fetches and checks the run's geometry before telling the server anything, as iOS's
     * `TripSession.start` does: if there is nothing to judge adherence against, nothing should be
     * started, so a retry does not run into "trip already active".
     */
    private suspend fun startRun(runId: String, serviceDate: String): StartOutcome {
        val geometry = catalogRepository.trip(runId).getOrElse { return it.toStartOutcome() }
        // The server dates the run by the day it runs on now. If the service day has rolled over
        // at 03:00 since the list was loaded, that is not the list's date, and the feed would
        // carry one day's start_date against the other day's schedule.
        if (geometry.serviceDate != serviceDate) return StartOutcome.Refused(TripError.TRIP_NOT_ACTIVE)
        if (AdherenceEvaluator.of(geometry) == null) return StartOutcome.Refused(TripError.NO_GEOMETRY)
        tripRepository.start(vehicleId, routeId, runId, serviceDate).onFailure { return it.toStartOutcome() }
        // Best-effort, as the other writes after a start are: without it the trip still reports,
        // and the tracking screen says the schedule is unavailable.
        recordLocally("trip geometry") { tripGeometryStore.save(geometry) }
        return StartOutcome.Started
    }
}
