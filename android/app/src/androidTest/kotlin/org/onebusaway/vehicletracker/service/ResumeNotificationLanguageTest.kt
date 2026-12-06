package org.onebusaway.vehicletracker.service

import android.Manifest
import android.app.LocaleManager
import android.app.Notification
import android.app.NotificationManager
import android.content.Context
import android.content.Intent
import android.content.res.Configuration
import android.os.Build
import android.os.LocaleList
import android.os.SystemClock
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assume.assumeTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.onebusaway.vehicletracker.R
import org.onebusaway.vehicletracker.sayLanguageAtStart

/** Long enough for Android to have applied a language change's updates of "Reports paused". */
private const val UPDATES_LAND_MS = 1_000L

/**
 * "Reports paused" asks the driver to act, so one that is showing says it again in a new language at once, as the
 * ongoing notification does. en-XA, a debug build's accented English, stands in for another language.
 */
@RunWith(AndroidJUnit4::class)
class ResumeNotificationLanguageTest {
    private val context = InstrumentationRegistry.getInstrumentation().targetContext
    private val manager = context.getSystemService(NotificationManager::class.java)

    @Before
    fun allowNotifications() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            InstrumentationRegistry.getInstrumentation().uiAutomation
                .grantRuntimePermission(context.packageName, Manifest.permission.POST_NOTIFICATIONS)
        }
    }

    @After
    fun takeItDown() {
        TrackingNotification(context).cancel()
        // Android takes it down off this thread: the next test must not find it still showing.
        assertEquals(null, shownTitleOnceIt(null))
    }

    private fun inLanguage(tag: String): Context =
        context.createConfigurationContext(Configuration(context.resources.configuration).apply { setLocales(LocaleList.forLanguageTags(tag)) })

    private fun titleIn(language: Context) = language.getString(R.string.tracking_notification_resume_title)

    private fun shownTitle(): String? = manager.activeNotifications.firstOrNull { it.id == RESUME_NOTIFICATION_ID }
        ?.notification?.extras?.getCharSequence(Notification.EXTRA_TITLE)?.toString()

    /** The title "Reports paused" shows once Android has handled the posts, which it does off this thread. */
    private fun shownTitleOnceIt(expected: String?): String? {
        val deadline = SystemClock.uptimeMillis() + 10_000
        var title = shownTitle()
        while (title != expected && SystemClock.uptimeMillis() < deadline) {
            SystemClock.sleep(50)
            title = shownTitle()
        }
        return title
    }

    @Test
    fun aNewPhoneLanguageSaysReportsPausedAgainInIt() {
        val english = titleIn(context)
        val accented = titleIn(inLanguage("en-XA"))
        assertNotEquals("this debug build has en-XA strings", english, accented)
        TrackingNotification(context).postResumeIfPermitted()
        assertEquals(english, shownTitleOnceIt(english))

        // What Android hands the receiver after the phone's language changed.
        LanguageChangeReceiver().onReceive(inLanguage("en-XA"), Intent(Intent.ACTION_LOCALE_CHANGED))

        assertEquals(accented, shownTitleOnceIt(accented))
    }

    /**
     * The app's language changed while the app was not running, as a language chosen for it alone in the phone's
     * Settings does on Android 13 and up, and Android tells no one. The test can't restart its own process, so it does
     * what TrackerApp does as it starts.
     */
    @Test
    fun aStartSaysReportsPausedInTheLanguageTheAppShowsNow() {
        val shownNow = titleIn(context)
        val before = inLanguage("en-XA")
        assertNotEquals("this debug build has en-XA strings", shownNow, titleIn(before))
        // Posted by the process before, in the language the app showed then.
        TrackingNotification(before).postResumeIfPermitted()
        assertEquals(titleIn(before), shownTitleOnceIt(titleIn(before)))

        sayLanguageAtStart(context)

        assertEquals(shownNow, shownTitleOnceIt(shownNow))
    }

    @Test
    fun aNewLanguagePostsNoReportsPausedThatWasNotShowing() {
        LanguageChangeReceiver().onReceive(inLanguage("en-XA"), Intent(Intent.ACTION_LOCALE_CHANGED))

        // Nothing to wait for if it works, so this gives a post the time Android takes to show one.
        SystemClock.sleep(1_000)
        assertEquals(null, shownTitle())
    }

    @Test
    fun aLanguageChosenForTheAppAloneSaysReportsPausedAgainInIt() {
        assumeTrue("a language for one app comes with Android 13", Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU)
        // In the language the app shows now: the phone's, or one already chosen for the app.
        val asItWas = titleIn(context)
        val accented = titleIn(inLanguage("en-XA"))
        assertNotEquals("this debug build has en-XA strings", asItWas, accented)
        TrackingNotification(context).postResumeIfPermitted()
        assertEquals(asItWas, shownTitleOnceIt(asItWas))
        val locales = context.getSystemService(LocaleManager::class.java)
        val chosenBefore = locales.applicationLocales

        try {
            locales.applicationLocales = LocaleList.forLanguageTags("en-XA")

            assertEquals(accented, shownTitleOnceIt(accented))
        } finally {
            // A change of language posts "Reports paused" twice, as the app and its receiver both hear of it. Changed
            // back a few tens of milliseconds later, the app posts the first language last, yet the notification
            // sometimes keeps the other one. No driver changes language twice that fast, so this change's posts land
            // before the next change's are made. No condition can say when they have: the first post already shows
            // the text the second one has.
            SystemClock.sleep(UPDATES_LAND_MS)
            // Back to the language the app had, before any other test reads a string.
            locales.applicationLocales = chosenBefore
            assertEquals(asItWas, shownTitleOnceIt(asItWas))
        }
    }
}
