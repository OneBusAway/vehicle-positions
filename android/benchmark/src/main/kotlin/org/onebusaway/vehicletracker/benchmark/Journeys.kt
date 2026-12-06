package org.onebusaway.vehicletracker.benchmark

import android.os.SystemClock
import androidx.benchmark.macro.MacrobenchmarkScope
import androidx.test.platform.app.InstrumentationRegistry
import androidx.test.uiautomator.By
import androidx.test.uiautomator.BySelector
import androidx.test.uiautomator.Direction
import androidx.test.uiautomator.UiObject2
import androidx.test.uiautomator.Until
import java.util.regex.Pattern

// The driver's journeys through the app, shared by the benchmarks and the baseline profile generator so both measure
// and warm up the same code. They run against the local benchmark server and its seeded driver (README.md), and find
// screens by the words a driver sees.

const val PACKAGE = "org.onebusaway.vehicletracker"

/**
 * Where the benchmark server is; each value can be overridden with an instrumentation argument of that name. The
 * device reaches it through `adb reverse` (README.md), so an emulator and a phone over USB use the same address.
 */
object BenchServer {
    private val args get() = InstrumentationRegistry.getArguments()
    val url: String get() = args.getString("benchServer") ?: "http://127.0.0.1:8083"
    val email: String get() = args.getString("benchEmail") ?: "driver@bench.test"
    val password: String get() = args.getString("benchPassword") ?: "bench-driver-1"
}

private const val TIMEOUT_MS = 20_000L
private const val SIGN_IN_FIELDS = 3

private val signInScreen = By.text("Use your driver account for this agency.")
private val vehicleScreen = By.text("Choose your vehicle")
private val routeScreen = By.text("Choose a route")
private val runScreen = By.text("Choose a run")
private val endTripButton = By.text("End trip")
private val settingsScreen = By.text("Settings")
private val myTripsRow = By.text("My trips")
private val myTripsList = By.text(Pattern.compile("Today|Yesterday|No trips yet|.*, \\d{4}"))

private fun MacrobenchmarkScope.waitFor(selector: BySelector, timeoutMs: Long = TIMEOUT_MS): UiObject2 =
    device.wait(Until.findObject(selector), timeoutMs) ?: error("Timed out waiting for $selector")

private fun MacrobenchmarkScope.has(selector: BySelector, timeoutMs: Long = 1_000): Boolean =
    device.wait(Until.hasObject(selector), timeoutMs) == true

/**
 * Waits for [screen] and for [previous] to leave. Taps are ignored until a screen change has finished (the app's
 * guard against double taps), and the previous screen is drawn until then.
 */
private fun MacrobenchmarkScope.arrive(screen: BySelector, previous: BySelector) {
    waitFor(screen)
    device.wait(Until.gone(previous), TIMEOUT_MS)
}

/**
 * Taps [target] until [next] appears. A tap made in the moment a screen change is finishing can still be ignored by
 * the app's double-tap guard, so a lost tap is retried; once one lands, the guard ignores the rest.
 */
private fun MacrobenchmarkScope.tapUntil(target: BySelector, next: BySelector, previous: BySelector) {
    repeat(5) {
        waitFor(target).click()
        if (device.wait(Until.hasObject(next), 3_000) == true) {
            arrive(next, previous)
            return
        }
    }
    error("Tapping $target never opened $next")
}

private fun MacrobenchmarkScope.keyboardShown(): Boolean =
    device.executeShellCommand("dumpsys input_method").contains("mInputShown=true")

/** Back closes the keyboard when it is up, and would leave the screen when it is not. */
private fun MacrobenchmarkScope.hideKeyboard() {
    if (keyboardShown()) device.pressBack()
}

/** Everything a trip start asks for, granted up front so Android's own permission screens stay out of the numbers. */
fun MacrobenchmarkScope.grantTripPermissions() {
    listOf("ACCESS_FINE_LOCATION", "ACCESS_COARSE_LOCATION", "ACCESS_BACKGROUND_LOCATION", "POST_NOTIFICATIONS").forEach {
        device.executeShellCommand("pm grant $PACKAGE android.permission.$it")
    }
    device.executeShellCommand("dumpsys deviceidle whitelist +$PACKAGE")
}

fun MacrobenchmarkScope.waitForVehicles() {
    waitFor(vehicleScreen)
}

/**
 * Closes a first-use tip, such as the run board's or the sent count's, so it does not sit over what the journey taps
 * next. Each shows once per driver on a phone, so most iterations find none.
 */
private fun MacrobenchmarkScope.dismissTip() {
    device.findObject(By.text("Got it"))?.click()
}

/** Fills the first sign-in (server, email, password), skips the welcome a new driver gets, and lands on vehicles. */
fun MacrobenchmarkScope.signIn() {
    // On a slow, uncompiled first start the form's fields can appear a few frames apart.
    val deadline = SystemClock.uptimeMillis() + TIMEOUT_MS
    var fields = device.findObjects(By.clazz("android.widget.EditText"))
    while (fields.size != SIGN_IN_FIELDS && SystemClock.uptimeMillis() < deadline) {
        SystemClock.sleep(100)
        fields = device.findObjects(By.clazz("android.widget.EditText"))
    }
    check(fields.size == SIGN_IN_FIELDS) {
        val onScreen = device.findObjects(By.text(Pattern.compile(".+"))).map { it.text }
        "Expected the first sign-in's three fields, found ${fields.size}, with on screen: $onScreen"
    }
    val (server, email, password) = fields.sortedBy { it.visibleBounds.top }
    server.text = BenchServer.url
    email.text = BenchServer.email
    password.text = BenchServer.password
    hideKeyboard()
    // The screen's title says Sign in too; the button's label is the lower of the two.
    device.findObjects(By.text("Sign in")).maxBy { it.visibleBounds.top }.click()
    // On a phone, Google can offer to save the password the first time; Back dismisses it.
    if (device.wait(Until.hasObject(By.pkg(PACKAGE).depth(0)), 2_000) != true) device.pressBack()
    // A driver new to this phone gets the welcome first, once.
    if (device.wait(Until.hasObject(By.text("Skip")), 5_000) == true && !has(vehicleScreen, 0)) {
        waitFor(By.text("Skip")).click()
    }
    waitFor(vehicleScreen)
}

/** Starts the app in a fresh process, signed in on the vehicle screen with no trip running. */
fun MacrobenchmarkScope.openFreshOnVehicles() {
    killProcess()
    startActivityAndWait()
    if (has(signInScreen, 3_000)) signIn()
    endTripIfRunning()
    waitFor(vehicleScreen)
}

fun MacrobenchmarkScope.openRoutes() {
    tapUntil(By.text("Vehicle 4317"), next = routeScreen, previous = vehicleScreen)
}

fun MacrobenchmarkScope.openRuns() {
    tapUntil(By.desc("Route 7"), next = runScreen, previous = routeScreen)
}

/** Flings the screen's main list down then up, [times] each way. */
fun MacrobenchmarkScope.flingList(times: Int) {
    val list = device.findObjects(By.scrollable(true)).maxByOrNull { it.visibleBounds.height() }
        ?: error("No scrollable list")
    list.setGestureMargin(device.displayWidth / 5)
    repeat(times) { list.fling(Direction.DOWN); device.waitForIdle() }
    repeat(times) { list.fling(Direction.UP); device.waitForIdle() }
}

fun MacrobenchmarkScope.searchRoutes() {
    val field = waitFor(By.clazz("android.widget.EditText"))
    field.text = "7"
    SystemClock.sleep(1_000)
    field.text = ""
    SystemClock.sleep(1_000)
    hideKeyboard()
}

fun MacrobenchmarkScope.switchDirection() {
    waitFor(By.text("To Mount Baker")).click()
    SystemClock.sleep(1_000)
    waitFor(By.textStartsWith("To Downtown Seattle")).click()
    SystemClock.sleep(1_000)
}

fun MacrobenchmarkScope.backAndForward() {
    device.pressBack()
    arrive(routeScreen, previous = runScreen)
    device.pressBack()
    arrive(vehicleScreen, previous = routeScreen)
    openRoutes()
    openRuns()
}

/** Settings from the vehicle screen, down its page, then My trips and down its list, and Back to the vehicles. */
fun MacrobenchmarkScope.settingsAndMyTrips() {
    tapUntil(By.desc("Settings"), next = settingsScreen, previous = vehicleScreen)
    flingList(times = 1)
    val page = device.findObjects(By.scrollable(true)).maxByOrNull { it.visibleBounds.height() } ?: error("No Settings list")
    page.scrollUntil(Direction.DOWN, Until.findObject(myTripsRow))
    tapUntil(myTripsRow, next = myTripsList, previous = settingsScreen)
    if (device.findObjects(By.scrollable(true)).isNotEmpty()) flingList(times = 1)
    // Back on Settings, still scrolled down to its My trips row: its title is off the top by then.
    device.pressBack()
    arrive(myTripsRow, previous = myTripsList)
    device.pressBack()
    arrive(vehicleScreen, previous = myTripsRow)
}

/**
 * Starts the run tagged Now (or Next), confirms the start, and waits for Tracking. On a fresh device Google's one-time
 * Location Accuracy prompt can appear, and if a permission was revoked the app's checklist and its location notice
 * do; each is answered. The first trip on a phone also shows a tip, which is closed.
 */
fun MacrobenchmarkScope.startTripOnNowRun() {
    dismissTip()
    waitFor(By.text(Pattern.compile("Now|Next"))).click()
    waitFor(By.text("Start trip")).click()
    val deadline = SystemClock.uptimeMillis() + 60_000
    while (SystemClock.uptimeMillis() < deadline && !has(endTripButton)) {
        device.findObject(By.text("Turn on"))?.click()
        device.findObject(By.text("Agree"))?.click()
        device.findObject(By.text("Continue"))?.click()
    }
    waitFor(endTripButton)
    dismissTip()
}

/** The first trip on a device downloads the street map; the note above the trip bar goes when it is ready. */
fun MacrobenchmarkScope.waitForStreetMap() {
    check(device.wait(Until.gone(By.textStartsWith("Downloading map")), 60_000) == true) {
        "The street map was still downloading after a minute"
    }
}

fun MacrobenchmarkScope.watchTracking(seconds: Long) {
    SystemClock.sleep(seconds * 1_000)
}

fun MacrobenchmarkScope.openAndClosePanel(times: Int) {
    repeat(times) {
        val bar = waitFor(endTripButton).visibleBounds
        val x = device.displayWidth / 3
        device.swipe(x, bar.centerY(), x, bar.centerY() - device.displayHeight / 2, 25)
        SystemClock.sleep(1_500)
        device.pressBack()
        SystemClock.sleep(1_500)
    }
}

fun MacrobenchmarkScope.openAndCancelEndTrip(times: Int) {
    repeat(times) {
        waitFor(endTripButton).click()
        waitFor(By.text("End this trip?"))
        waitFor(By.text("Keep going")).click()
        device.wait(Until.gone(By.text("End this trip?")), TIMEOUT_MS)
    }
}

/** Ends the running trip through the dialog: its End trip button is the lower of the two on screen. */
fun MacrobenchmarkScope.endTrip() {
    waitFor(endTripButton).click()
    waitFor(By.text("End this trip?"))
    device.findObjects(endTripButton).maxBy { it.visibleBounds.top }.click()
    // The driver's first End trip on a phone puts "First trip done" over the vehicle screen, once.
    if (device.wait(Until.hasObject(By.text("First trip done")), 5_000) == true) waitFor(By.text("OK")).click()
    waitFor(vehicleScreen, 30_000)
}

fun MacrobenchmarkScope.resumeTrip() {
    waitFor(By.text("Resume your trip?"))
    waitFor(By.text("Resume trip")).click()
    waitFor(endTripButton)
    dismissTip()
}

/** Leaves no trip open on the server, so the next start is not refused. */
fun MacrobenchmarkScope.endTripIfRunning() {
    if (has(By.text("Resume your trip?"))) resumeTrip()
    if (has(endTripButton)) endTrip()
}
