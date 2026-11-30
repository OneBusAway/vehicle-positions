package org.onebusaway.vehicletracker.service

import android.app.NotificationManager
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent

/**
 * For a new language, the phone's or the app's own: names the trip's channels again, and posts "Reports paused" again
 * if it is showing, so it reads in the new language at once rather than when it is next posted. Posted again, it stays
 * silent. The service posts the ongoing notification again itself, as only it knows what that says.
 */
fun sayTripNotificationsAgain(context: Context) {
    renameTripChannels(context)
    val manager = context.getSystemService(NotificationManager::class.java) ?: return
    if (manager.activeNotifications.any { it.id == RESUME_NOTIFICATION_ID }) {
        TrackingNotification(context).postResumeIfPermitted()
    }
}

/**
 * Says the trip's notifications again when the phone's language changes. Android sends this to apps that are not
 * running too, so the app's notification settings name the channels in the new language straight away. A language
 * chosen for the app alone, on Android 13 and up, comes as a configuration change instead, which TrackerApp handles.
 */
class LanguageChangeReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action == Intent.ACTION_LOCALE_CHANGED) sayTripNotificationsAgain(context)
    }
}
