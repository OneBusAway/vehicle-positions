package org.onebusaway.vehicletracker.ui.permissions

import android.Manifest
import android.app.Activity
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.location.LocationManager
import android.net.Uri
import android.os.Build
import android.os.PowerManager
import android.provider.Settings
import androidx.activity.compose.LocalActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.ActivityResultLauncher
import androidx.activity.result.IntentSenderRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.listSaver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalContext
import androidx.core.app.ActivityCompat
import androidx.core.content.ContextCompat
import androidx.core.location.LocationManagerCompat
import androidx.lifecycle.compose.LifecycleResumeEffect
import com.google.android.gms.location.LocationRequest
import com.google.android.gms.location.LocationServices
import com.google.android.gms.location.LocationSettingsRequest
import com.google.android.gms.location.Priority

private const val LOCATION_INTERVAL_MS = 10_000L

/**
 * The checklist before a trip, as [rememberPermissionFlow] runs it: whether it is on screen, where the sequence is, and
 * what the phone has granted. The board under it calls [start] when a run is tapped.
 */
@Stable
class PermissionFlowController internal constructor(
    flow: PermissionFlowState = PermissionFlowState(),
    visible: Boolean = false,
    asking: Boolean = false,
    private val readGrants: () -> Grants,
) {
    internal var flow by mutableStateOf(flow)
        private set
    internal var grants by mutableStateOf(readGrants())
        private set
    var visible by mutableStateOf(visible)
        private set

    /** Android has been asked at this step and has not answered yet. */
    internal var asking = asking
        private set

    /** The location checks sent to Play services so far, the latest last: an answer counts only for the latest. */
    private var locationChecks = 0

    /** A location check goes to Play services: its answer is read with the number this gives it. */
    internal fun startLocationCheck(): Int = ++locationChecks

    /**
     * Whether Play services' answer to [check] is for this checklist: its page is up, it is still checking location, and
     * [check] is the latest. Back hides the checklist and ends the check while the page under it stays up, and the driver
     * who left must not be shown Google's prompt. A run tapped again before the answer comes sends a check of its own,
     * and the old answer must not stand for it.
     */
    internal fun answersLocationCheck(pageShown: Boolean, check: Int): Boolean =
        pageShown && flow.step == PermissionStep.CHECK_LOCATION_SETTINGS && check == locationChecks

    internal val checklist: List<ChecklistRow> get() = flow.checklist(grants)

    /**
     * Android's next prompt is for location or background location, and this phone has not [agreed] to the location
     * notice, so the ask waits for it. Unread, it waits too. Precise location already granted is answered with no
     * prompt, as when a run starts with nothing missing, so that ask does not wait.
     */
    internal fun waitsOnNotice(agreed: Boolean?): Boolean = agreed != true && when (flow.step) {
        PermissionStep.REQUEST_LOCATION -> !grants.fine
        PermissionStep.REQUEST_BACKGROUND -> true
        else -> false
    }

    /** The location notice is up in place of Android's prompt ([waitsOnNotice]), once the phone's answer is read. */
    fun showsNotice(agreed: Boolean?): Boolean = agreed == false && waitsOnNotice(agreed)

    /** Not now, or Back, on the notice. */
    fun declineNotice() = dispatch(PermissionEvent.NoticeDeclined)
    internal val canContinue: Boolean get() = flow.continueEvent != null

    internal fun dispatch(event: PermissionEvent) {
        grants = readGrants()
        val next = flow.next(event, grants)
        if (next.step != flow.step) asking = false
        flow = next
        // A run that started without the checklist shows it once a step needs the driver.
        if (flow.waitsForDriver) visible = true
    }

    /** A run was tapped: with nothing missing the run starts straight away, as it did before; otherwise it explains first. */
    fun start() {
        grants = readGrants()
        flow = PermissionFlowState()
        visible = !grants.hasEverything
        if (!visible) dispatch(PermissionEvent.Begin)
    }

    /** Marked before the launch, which can answer at once and so move the sequence on. */
    internal fun <I> ask(launcher: ActivityResultLauncher<I>, input: I) {
        asking = true
        launcher.launch(input)
    }

    internal fun onContinue() {
        flow.continueEvent?.let(::dispatch)
    }

    internal fun onRowAction() = dispatch(PermissionEvent.AskAgain)

    /** Back leaves the checklist and the run with it. */
    fun cancel() {
        visible = false
        dispatch(PermissionEvent.Cancel)
    }

    internal fun started() {
        visible = false
        dispatch(PermissionEvent.Started)
    }

    /** Something may have been changed in Android's settings while the app was away. */
    internal fun refresh() {
        grants = readGrants()
    }
}

/**
 * Keeps the checklist through a rotation, or Android closing the app while its settings are open. An answer to a prompt
 * that was out comes back to the activity that replaces this one, so it needs the step that asked.
 */
private fun permissionFlowSaver(readGrants: () -> Grants) = listSaver<PermissionFlowController, Any>(
    save = { listOf(it.flow.step, it.flow.locationDeniedForGood, it.flow.locationAskUnanswered, it.visible, it.asking) },
    restore = {
        PermissionFlowController(
            flow = PermissionFlowState(it[0] as PermissionStep, it[1] as Boolean, it[2] as Boolean),
            visible = it[3] as Boolean,
            asking = it[4] as Boolean,
            readGrants = readGrants,
        )
    },
)

private fun Context.granted(permission: String): Boolean =
    ContextCompat.checkSelfPermission(this, permission) == PackageManager.PERMISSION_GRANTED

/** What the phone has granted right now. A permission Android does not have yet reads as not granted. */
internal fun grantsOf(context: Context): Grants = Grants(
    sdk = Build.VERSION.SDK_INT,
    fine = context.granted(Manifest.permission.ACCESS_FINE_LOCATION),
    coarse = context.granted(Manifest.permission.ACCESS_COARSE_LOCATION),
    background = Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q && context.granted(Manifest.permission.ACCESS_BACKGROUND_LOCATION),
    notifications = Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU && context.granted(Manifest.permission.POST_NOTIFICATIONS),
    batteryExempt = context.getSystemService(PowerManager::class.java)?.isIgnoringBatteryOptimizations(context.packageName) == true,
)

/** Whether location is on for the whole phone. Cheap, unlike Play services' check on the way to a trip. */
internal fun locationServicesOn(context: Context): Boolean =
    context.getSystemService(LocationManager::class.java)?.let(LocationManagerCompat::isLocationEnabled) == true

/**
 * Runs the sequence in [next] that must pass before a trip can start, launching Android's prompts as the steps reach
 * them while the checklist stays on screen beneath. [onReady] fires once every step has been granted, or declined where
 * declining is allowed. Location and background location wait for the location notice until this phone has
 * [noticeAgreed] to it ([PermissionFlowController.showsNotice]).
 */
@Composable
fun rememberPermissionFlow(onReady: () -> Unit, noticeAgreed: Boolean?): PermissionFlowController {
    val activity = LocalActivity.current
    return rememberPermissionFlow(onReady, noticeAgreed, showsLocationRationale = { activity.showsLocationRationale() })
}

/**
 * [showsLocationRationale] is Android's rationale for location, and [readGrants] what the phone has granted, which a
 * test cannot set by answering a real prompt.
 */
@Composable
internal fun rememberPermissionFlow(
    onReady: () -> Unit,
    noticeAgreed: Boolean?,
    showsLocationRationale: () -> Boolean,
    readGrants: (Context) -> Grants = ::grantsOf,
): PermissionFlowController {
    val context = LocalContext.current
    val controller = rememberSaveable(saver = permissionFlowSaver { readGrants(context) }) {
        PermissionFlowController { readGrants(context) }
    }
    val latestOnReady by rememberUpdatedState(onReady)

    val settingsClient = remember { LocationServices.getSettingsClient(context) }

    // Read as each ask goes out: with the one read after the answer, it tells a refusal for good from a dismissed prompt.
    // Saved with the controller, since a restored step that is still asking does not read it again.
    var rationaleBeforeAsk by rememberSaveable { mutableStateOf(false) }
    val locationPermsLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestMultiplePermissions(),
    ) { results ->
        controller.dispatch(
            PermissionEvent.LocationAnswered(
                fine = results[Manifest.permission.ACCESS_FINE_LOCATION] == true,
                coarse = results[Manifest.permission.ACCESS_COARSE_LOCATION] == true,
                rationaleBefore = rationaleBeforeAsk,
                rationaleAfter = showsLocationRationale(),
            ),
        )
    }

    val appSettingsLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.StartActivityForResult(),
    ) { controller.dispatch(PermissionEvent.SettingsClosed) }

    val backgroundLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) { controller.dispatch(PermissionEvent.BackgroundAnswered) }

    val notificationsLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) { controller.dispatch(PermissionEvent.NotificationsAnswered) }

    val batteryLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.StartActivityForResult(),
    ) { controller.dispatch(PermissionEvent.BatteryAnswered) }

    val settingsResolutionLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.StartIntentSenderForResult(),
    ) { result -> controller.dispatch(PermissionEvent.LocationServicesChecked(on = result.resultCode == Activity.RESULT_OK)) }

    // Play services can answer after the page has gone, as after Back or a rotation, when its launcher is unregistered.
    val shown = remember { PageShown() }
    DisposableEffect(Unit) { onDispose { shown.isShown = false } }

    LifecycleResumeEffect(controller) {
        controller.refresh()
        onPauseOrDispose {}
    }

    // Again once the step stops waiting on the notice: agreed to, or precise location granted meanwhile in Android's
    // settings, which needs no prompt.
    LaunchedEffect(controller.flow.step, controller.waitsOnNotice(noticeAgreed)) {
        // Restored with Android still asking: its answer comes back to the launchers here, so it is not asked twice.
        if (controller.asking) return@LaunchedEffect
        if (controller.waitsOnNotice(noticeAgreed)) return@LaunchedEffect
        when (controller.flow.step) {
            PermissionStep.REQUEST_LOCATION -> {
                rationaleBeforeAsk = showsLocationRationale()
                controller.ask(locationPermsLauncher, LOCATION_PERMISSIONS)
            }
            PermissionStep.OPEN_APP_SETTINGS -> controller.ask(appSettingsLauncher, appDetailsIntent(context))
            PermissionStep.REQUEST_BACKGROUND -> controller.ask(backgroundLauncher, Manifest.permission.ACCESS_BACKGROUND_LOCATION)
            PermissionStep.REQUEST_NOTIFICATIONS -> controller.ask(notificationsLauncher, Manifest.permission.POST_NOTIFICATIONS)
            PermissionStep.REQUEST_BATTERY -> controller.ask(batteryLauncher, batteryOptimizationIntent(context))
            PermissionStep.CHECK_LOCATION_SETTINGS -> {
                val check = controller.startLocationCheck()
                settingsClient.checkLocationSettings(locationSettingsRequest())
                    .addOnSuccessListener {
                        if (controller.answersLocationCheck(shown.isShown, check)) controller.dispatch(PermissionEvent.LocationServicesChecked(on = true))
                    }
                    .addOnFailureListener { exception ->
                        controller.onLocationOff(exception, shown.isShown, check) { controller.ask(settingsResolutionLauncher, it) }
                    }
            }
            PermissionStep.READY -> {
                latestOnReady()
                controller.started()
            }
            else -> Unit
        }
    }

    return controller
}

/**
 * Play services' answer that location is off, for the checklist: Google's prompt through [ask], or location counted off
 * where the phone has none, for [check]. Nothing once the page has gone, as on the Settings pages ([answerLocationOff]),
 * nor once the checklist has stopped checking or sent a newer check ([PermissionFlowController.answersLocationCheck]).
 */
internal fun PermissionFlowController.onLocationOff(exception: Exception, pageShown: Boolean, check: Int, ask: (IntentSenderRequest) -> Unit) =
    answerLocationOff(exception, answersLocationCheck(pageShown, check), ask, openSettings = { dispatch(PermissionEvent.LocationServicesChecked(on = false)) })

/** What a trip asks of the phone's location services. */
internal fun locationSettingsRequest(): LocationSettingsRequest =
    LocationSettingsRequest.Builder()
        .addLocationRequest(LocationRequest.Builder(Priority.PRIORITY_HIGH_ACCURACY, LOCATION_INTERVAL_MS).build())
        .build()

// Fine and coarse are asked together, as Android 12 and later require.
internal val LOCATION_PERMISSIONS = arrayOf(Manifest.permission.ACCESS_FINE_LOCATION, Manifest.permission.ACCESS_COARSE_LOCATION)

private fun Activity?.showsLocationRationale(): Boolean =
    this != null && LOCATION_PERMISSIONS.any { ActivityCompat.shouldShowRequestPermissionRationale(this, it) }

/** The app's own page in the phone's settings. */
internal fun appDetailsIntent(context: Context) =
    Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.fromParts("package", context.packageName, null))

internal fun batteryOptimizationIntent(context: Context) =
    Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS).apply {
        data = Uri.parse("package:${context.packageName}")
    }
