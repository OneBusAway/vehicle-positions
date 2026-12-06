package org.onebusaway.vehicletracker.service

import android.Manifest
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.view.View
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import org.onebusaway.vehicletracker.MainActivity
import org.onebusaway.vehicletracker.R
import org.onebusaway.vehicletracker.data.ReportsWaiting
import org.onebusaway.vehicletracker.data.TrackingProblem
import org.onebusaway.vehicletracker.ui.bidiIsolated
import org.onebusaway.vehicletracker.ui.tracking.formatClock
import org.onebusaway.vehicletracker.ui.tracking.waitingWords
import java.util.Locale

const val NOTIFICATION_ID = 1001

/**
 * "Reports paused" has an id of its own, so it is always a new notification and sounds. Posted over the ongoing one
 * under its id, it would be an update, which setOnlyAlertOnce keeps silent, and the service cannot reliably cancel the
 * ongoing one first: Android clears its foreground flag after stopForeground returns, and ignores the cancel until then.
 */
const val RESUME_NOTIFICATION_ID = 1002
private const val CHANNEL_ID = "tracking"
private const val ATTENTION_CHANNEL_ID = "tracking_attention"

/**
 * The trip's two channels, named in the language [context] shows: the ongoing notification's at importance LOW, the
 * resume one's at DEFAULT.
 */
private fun tripChannels(context: Context): List<NotificationChannel> = listOf(
    NotificationChannel(
        CHANNEL_ID,
        context.getString(R.string.tracking_notification_channel_name),
        NotificationManager.IMPORTANCE_LOW,
    ),
    // A channel of its own, because Android never changes a channel's importance once it exists: the resume
    // notification asks the driver to act, so it makes a sound, and the ongoing one stays quiet.
    NotificationChannel(
        ATTENTION_CHANNEL_ID,
        context.getString(R.string.tracking_notification_attention_channel_name),
        NotificationManager.IMPORTANCE_DEFAULT,
    ),
)

/**
 * The trip's channels the driver has turned off in the phone's settings, by id. The app still posts to them, but nothing
 * shows. One the phone doesn't have yet, before the first trip, isn't off: it's made on when the trip starts.
 */
fun tripChannelsOff(context: Context): List<String> {
    val manager = context.getSystemService(NotificationManager::class.java) ?: return emptyList()
    return listOf(CHANNEL_ID, ATTENTION_CHANNEL_ID).filter { manager.getNotificationChannel(it)?.importance == NotificationManager.IMPORTANCE_NONE }
}

/**
 * Names the trip's channels again in the language [context] shows now, for the app's notification settings, which
 * list them in the language they were last named in. Only the channels the phone already has: a driver who has not
 * started a trip has none, and gets them in the right language when the first trip starts.
 */
fun renameTripChannels(context: Context) {
    val manager = context.getSystemService(NotificationManager::class.java) ?: return
    // Creating a channel again under its id renames it, and keeps the importance and whatever the driver changed.
    manager.createNotificationChannels(tripChannels(context).filter { manager.getNotificationChannel(it.id) != null })
}

/**
 * Builds the ongoing tracking notification and its "tap to resume" degraded-path variant, and posts them.
 * Creates their channels (a minSdk 26 requirement) on first use.
 */
class TrackingNotification(private val context: Context) {

    init {
        // Creating them again under the same ids renames them for drivers who already have them.
        context.getSystemService(NotificationManager::class.java)?.createNotificationChannels(tripChannels(context))
    }

    /** The language the app shows, which the notification's times are written in. */
    private fun appLocale(): Locale = context.resources.configuration.locales[0]

    /** Whether the notification's text reads right to left, in the language the app is shown in. */
    private fun rtl(): Boolean = context.resources.configuration.layoutDirection == View.LAYOUT_DIRECTION_RTL

    private fun contentIntent(): PendingIntent {
        val intent = Intent(context, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        return PendingIntent.getActivity(
            context,
            0,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }

    private fun baseBuilder(channelId: String, priority: Int): NotificationCompat.Builder =
        NotificationCompat.Builder(context, channelId)
            .setSmallIcon(R.drawable.ic_tracking_notification)
            .setOnlyAlertOnce(true)
            .setPriority(priority)
            .setCategory(NotificationCompat.CATEGORY_LOCATION_SHARING)
            .setContentIntent(contentIntent())

    /**
     * The ongoing notification while reports are being sent: the route and its status as the screen's card says
     * them, over the next stop, what is wrong or the reports waiting. [routeColor] tints it, as ARGB, when the schedule
     * gives one.
     */
    internal fun buildActiveNotification(text: NotificationText, routeColor: Int?): Notification =
        baseBuilder(CHANNEL_ID, NotificationCompat.PRIORITY_LOW)
            .setOngoing(true)
            // Shown as soon as the trip starts, rather than after Android's usual few seconds' wait.
            .setForegroundServiceBehavior(NotificationCompat.FOREGROUND_SERVICE_IMMEDIATE)
            .setContentTitle(title(text))
            .setContentText(line(text))
            .apply { routeColor?.let(::setColor) }
            .build()

    /**
     * Degraded-path variant shown when location updates stopped and need a foreground tap to resume, and by
     * [RestartTracking] for a trip it did not start again after a reboot or an update. It sounds once, posted under
     * [RESUME_NOTIFICATION_ID] rather than over the ongoing notification: posting it again while it is still showing
     * stays silent.
     */
    internal fun buildResumeNotification(): Notification =
        baseBuilder(ATTENTION_CHANNEL_ID, NotificationCompat.PRIORITY_DEFAULT)
            .setContentTitle(context.getString(R.string.tracking_notification_resume_title))
            .setContentText(context.getString(R.string.tracking_notification_resume_text))
            .setAutoCancel(true)
            .build()

    /** Posts [notification], built by [buildActiveNotification], in the ongoing notification's place. */
    fun postActiveIfPermitted(notification: Notification) = postIfPermitted(NOTIFICATION_ID, notification)

    /** Posts "Reports paused" under [RESUME_NOTIFICATION_ID]. */
    fun postResumeIfPermitted() = postIfPermitted(RESUME_NOTIFICATION_ID, buildResumeNotification())

    /**
     * On Android 13+ a driver who denied notifications has nothing to replace, and the foreground service keeps running
     * without one, so the post is skipped rather than handed to a call that requires POST_NOTIFICATIONS.
     */
    private fun postIfPermitted(id: Int, notification: Notification) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(context, Manifest.permission.POST_NOTIFICATIONS) !=
            PackageManager.PERMISSION_GRANTED
        ) {
            return
        }
        NotificationManagerCompat.from(context).notify(id, notification)
    }

    /**
     * Takes down both notifications, for a trip that has ended. While the service is in the foreground Android ignores
     * this for its ongoing notification, which goes when the service stops.
     */
    fun cancel() {
        val manager = NotificationManagerCompat.from(context)
        manager.cancel(NOTIFICATION_ID)
        manager.cancel(RESUME_NOTIFICATION_ID)
    }

    /** Takes down "Reports paused" once the service is reporting again. */
    fun cancelResume() {
        NotificationManagerCompat.from(context).cancel(RESUME_NOTIFICATION_ID)
    }

    private fun title(text: NotificationText): String {
        val status = when (val status = text.status) {
            is NotificationStatus.Minutes -> when {
                status.late > 0 -> context.resources.getQuantityString(R.plurals.tracking_adherence_minutes_late, status.late, status.late)
                status.late < 0 -> context.resources.getQuantityString(R.plurals.tracking_adherence_minutes_early, -status.late, -status.late)
                else -> context.getString(R.string.tracking_adherence_on_time)
            }
            NotificationStatus.OffRoute -> context.getString(R.string.tracking_adherence_off_route_short)
            NotificationStatus.WaitingForGps -> context.getString(R.string.tracking_adherence_waiting_for_gps)
            NotificationStatus.NoSchedule -> context.getString(R.string.tracking_adherence_no_schedule)
        }
        val route = text.route ?: return status
        return context.getString(R.string.tracking_notification_title, bidiIsolated(route, rtl()), status)
    }

    private fun line(text: NotificationText): String {
        text.waiting?.let { return waitingLine(it) }
        return problemLine(text)
    }

    /** The status card's waiting line, in the same words. */
    private fun waitingLine(waiting: ReportsWaiting): String =
        context.resources.getQuantityString(waitingWords(waiting.outlook), waiting.count, waiting.count)

    private fun problemLine(text: NotificationText): String = when (text.problem) {
        TrackingProblem.NONE -> {
            val reporting = context.getString(R.string.tracking_reports_reporting)
            val stop = text.nextStop
            val zone = text.zone
            if (stop != null && zone != null) {
                context.getString(R.string.tracking_notification_next, bidiIsolated(stop.name, rtl()), formatClock(stop.arrivalAt, zone, appLocale()), reporting)
            } else {
                reporting
            }
        }
        TrackingProblem.NO_NETWORK -> context.getString(R.string.tracking_problem_no_network)
        TrackingProblem.NO_GPS -> context.getString(R.string.tracking_problem_no_gps)
        TrackingProblem.CLOCK_SKEW -> context.getString(R.string.tracking_problem_clock_skew)
        TrackingProblem.AUTH_EXPIRED -> context.getString(R.string.tracking_notification_signed_out)
        TrackingProblem.REPORTS_REFUSED -> context.getString(R.string.tracking_notification_reports_refused)
        TrackingProblem.SERVER_ERROR -> context.getString(R.string.tracking_notification_server_error)
    }
}
