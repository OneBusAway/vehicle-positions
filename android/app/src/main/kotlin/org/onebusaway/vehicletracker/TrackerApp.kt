package org.onebusaway.vehicletracker

import android.app.Application
import android.content.Context
import android.content.res.Configuration
import android.os.LocaleList
import dagger.hilt.android.HiltAndroidApp
import org.onebusaway.vehicletracker.service.sayTripNotificationsAgain
import org.onebusaway.vehicletracker.ui.theme.themeController

@HiltAndroidApp
class TrackerApp : Application() {
    private var locales: LocaleList? = null

    override fun onCreate() {
        super.onCreate()
        themeController(this).start()
        locales = resources.configuration.locales
        sayLanguageAtStart(this)
    }

    // A new language for the app, from the phone's settings or the app's own, while it runs.
    override fun onConfigurationChanged(newConfig: Configuration) {
        super.onConfigurationChanged(newConfig)
        if (newConfig.locales == locales) return
        locales = newConfig.locales
        sayTripNotificationsAgain(this)
    }
}

/**
 * The app's language may have changed while it was not running, as a language chosen for the app alone in Settings on
 * Android 13 and up does, and Android tells no one. As the app starts, the trip's channels, and "Reports paused" if it
 * is showing, say it in the language the app shows now. A function of its own so a test can do what a cold start does:
 * it can't restart its own process.
 */
internal fun sayLanguageAtStart(context: Context) = sayTripNotificationsAgain(context)
