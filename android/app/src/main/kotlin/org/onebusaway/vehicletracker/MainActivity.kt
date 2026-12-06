package org.onebusaway.vehicletracker

import android.content.Context
import android.content.Intent
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.viewModels
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.Surface
import androidx.compose.ui.Modifier
import androidx.core.splashscreen.SplashScreen.Companion.installSplashScreen
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.lifecycleScope
import androidx.lifecycle.repeatOnLifecycle
import dagger.hilt.android.AndroidEntryPoint
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import org.onebusaway.vehicletracker.data.ServerSetup
import org.onebusaway.vehicletracker.data.SessionStore
import org.onebusaway.vehicletracker.data.TrackingRepository
import org.onebusaway.vehicletracker.data.map.MapRepository
import org.onebusaway.vehicletracker.data.map.refreshWhenSignedIn
import org.onebusaway.vehicletracker.service.ServiceController
import org.onebusaway.vehicletracker.service.rearmWhenActive
import org.onebusaway.vehicletracker.ui.AppNav
import org.onebusaway.vehicletracker.ui.AppNavViewModel
import org.onebusaway.vehicletracker.ui.map.preloadMapEngine
import org.onebusaway.vehicletracker.ui.setup.ServerSetupPrompt
import org.onebusaway.vehicletracker.ui.theme.AppTheme
import org.onebusaway.vehicletracker.ui.theme.themeController
import javax.inject.Inject

@AndroidEntryPoint
class MainActivity : ComponentActivity() {

    @Inject lateinit var serviceController: ServiceController
    @Inject lateinit var trackingRepository: TrackingRepository
    @Inject lateinit var sessionStore: SessionStore
    @Inject lateinit var mapRepository: MapRepository
    @Inject lateinit var serverSetup: ServerSetup

    private val navViewModel: AppNavViewModel by viewModels()

    // Before anything asks for the activity's resources, and so before Hilt has injected anything.
    override fun attachBaseContext(newBase: Context) {
        super.attachBaseContext(newBase)
        themeController(newBase).activityConfiguration()?.let(::applyOverrideConfiguration)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        val splash = installSplashScreen()
        super.onCreate(savedInstanceState)
        // Held until AppNavViewModel knows the first screen: a DataStore read, and up to the service's
        // announce grace when a trip is stored.
        splash.setKeepOnScreenCondition { navViewModel.startDestination.value == null }
        enableEdgeToEdge()
        // Every trip opens the map, so its engine loads in the background once the first screen has its content:
        // early enough to be ready for Tracking, late enough not to slow the app's start.
        fullyDrawnReporter.addOnReportDrawnListener {
            lifecycleScope.launch(Dispatchers.Default) { preloadMapEngine() }
        }
        setContent {
            AppTheme {
                // enableEdgeToEdge() makes the system bars transparent, so whatever is behind them shows
                // through: the Surface fills the whole window to put the theme's background there. Each
                // screen keeps clear of the bars and the keyboard itself (see AppNav), because Tracking
                // draws its map under them.
                Surface(modifier = Modifier.fillMaxSize()) {
                    AppNav(navViewModel = navViewModel)
                    ServerSetupPrompt(serverSetup)
                }
            }
        }
        // Not again when the activity is recreated, as on a rotation, which hands it the same intent.
        if (savedInstanceState == null) openSetupLink(intent)
        // Re-arms a service that is running without location updates: the degraded restart
        // path (SecurityException in the service). Watched while resumed rather than checked once,
        // because a START_STICKY restart can turn active after the activity has resumed. A stored
        // trip with no service running is not started here: that shift was interrupted, and the
        // resume prompt asks the driver.
        lifecycleScope.launch {
            repeatOnLifecycle(Lifecycle.State.RESUMED) {
                launch { rearmWhenActive(trackingRepository.state, serviceController::startTracking) }
                // Fetches the agency's street map, or checks it is current, whenever the app comes
                // to the front signed in, when the driver signs in, and each day it stays in front.
                refreshWhenSignedIn(sessionStore.session, mapRepository::refresh)
            }
        }
    }

    // The activity is singleTask, so a link that arrives while it runs comes here.
    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        openSetupLink(intent)
    }

    /**
     * A setup link, read once. Reopening the app from Recents after it was closed hands it the intent it was first
     * opened with, so that one is not a new link.
     */
    private fun openSetupLink(intent: Intent) {
        if (intent.action != Intent.ACTION_VIEW) return
        if (intent.flags and Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY != 0) return
        intent.dataString?.let(serverSetup::open)
    }
}
