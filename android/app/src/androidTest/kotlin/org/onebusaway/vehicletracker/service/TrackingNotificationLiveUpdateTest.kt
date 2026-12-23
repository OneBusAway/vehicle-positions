package org.onebusaway.vehicletracker.service

import android.app.Notification
import android.content.Context
import android.content.res.Configuration
import android.graphics.Bitmap
import android.graphics.Color
import android.graphics.drawable.Icon
import android.os.Build
import android.os.LocaleList
import android.text.TextPaint
import android.util.TypedValue
import androidx.compose.ui.graphics.toArgb
import androidx.core.app.NotificationCompat
import androidx.core.graphics.drawable.toBitmap
import androidx.core.graphics.get
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.filters.SdkSuppress
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assume.assumeTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.onebusaway.vehicletracker.R
import org.onebusaway.vehicletracker.data.TrackingProblem
import org.onebusaway.vehicletracker.ui.map.FALLBACK_ROUTE_COLOR
import org.onebusaway.vehicletracker.ui.theme.DarkColors
import org.onebusaway.vehicletracker.ui.theme.LightColors

/** The trip as a Live Update: what Android asks of one, and the chip's words, which are Android's own. */
@RunWith(AndroidJUnit4::class)
@SdkSuppress(minSdkVersion = Build.VERSION_CODES.BAKLAVA)
class TrackingNotificationLiveUpdateTest {
    private val context = InstrumentationRegistry.getInstrumentation().targetContext

    private fun text(
        status: NotificationStatus = NotificationStatus.Minutes(0),
        problem: TrackingProblem = TrackingProblem.NONE,
        progress: RouteProgress? = RouteProgress(vehicle = 40, nextStop = 55),
        route: String? = "7",
        headsign: String? = null,
    ) = NotificationText(route, status, nextStop = null, zone = null, problem, waiting = null, progress, headsign)

    private fun built(
        text: NotificationText,
        language: String = "en",
        routeColor: Int? = null,
        routeTextColor: Int? = null,
        night: Boolean = false,
        phone: Context = phone(language, night = night),
    ): Notification = TrackingNotification(phone).buildActiveNotification(text, routeColor, routeTextColor)

    private fun phone(language: String = "en", widthDp: Int = 440, fontScale: Float = 1f, night: Boolean = false): Context =
        context.createConfigurationContext(
            Configuration(context.resources.configuration).apply {
                setLocales(LocaleList.forLanguageTags(language))
                smallestScreenWidthDp = widthDp
                this.fontScale = fontScale
                uiMode = if (night) Configuration.UI_MODE_NIGHT_YES else Configuration.UI_MODE_NIGHT_NO
            },
        )

    private fun title(notification: Notification): String =
        requireNotNull(notification.extras.getCharSequence(Notification.EXTRA_TITLE)).toString()

    private fun badge(notification: Notification): Bitmap? = notification.getLargeIcon()?.loadDrawable(context)?.toBitmap()

    /** The badge's colour, just inside its top edge. */
    private fun badgeColor(notification: Notification): Int = requireNotNull(badge(notification)).let { it[it.width / 2, it.height / 20] }

    private fun bar(notification: Notification): NotificationCompat.ProgressStyle? =
        NotificationCompat.Style.extractStyleFromNotification(notification) as? NotificationCompat.ProgressStyle

    private fun chip(notification: Notification): String? = NotificationCompat.getShortCriticalText(notification)

    private val trips = listOf(
        built(text()),
        built(text(progress = null)),
        built(text(headsign = "Downtown"), routeColor = Color.RED),
        built(text(route = "Rapid Blue", headsign = "Downtown")),
    )

    @Test
    fun theTripAsksToBeALiveUpdateWithOrWithoutTheBar() {
        for (trip in trips) assertTrue(NotificationCompat.isRequestPromotedOngoing(trip))
    }

    @Test
    fun androidCanMakeTheTripALiveUpdate() {
        assumeTrue("Android 16.0 wants a colored background too, which later ones refuse", Build.VERSION.SDK_INT_FULL >= Build.VERSION_CODES_FULL.BAKLAVA_1)

        for (trip in trips) assertTrue(NotificationCompat.hasPromotableCharacteristics(trip))
    }

    @Test
    fun reportsPausedIsNotALiveUpdate() {
        val paused = TrackingNotification(context).buildResumeNotification()

        assertFalse(NotificationCompat.isRequestPromotedOngoing(paused))
        assertFalse(NotificationCompat.hasPromotableCharacteristics(paused))
    }

    @Test
    fun theBarIsTheRouteWithTheVehicleAndTheNextStop() {
        val bar = requireNotNull(bar(built(text(), routeColor = Color.RED)))

        assertEquals(ROUTE_PROGRESS_MAX, bar.progressMax)
        assertEquals(40, bar.progress)
        assertEquals(listOf(55), bar.progressPoints.map { it.position })
        assertEquals(listOf(Color.RED), bar.progressSegments.map { it.color })
        assertEquals(emptyList<Int>(), requireNotNull(bar(built(text(progress = RouteProgress(100, null))))).progressPoints.map { it.position })
    }

    @Test
    fun aRouteWithNoColourTakesTheMapsOwn() {
        assertEquals(listOf(FALLBACK_ROUTE_COLOR), requireNotNull(bar(built(text()))).progressSegments.map { it.color })
    }

    @Test
    fun withNothingToPlaceTheVehicleOnThereIsNoBar() {
        assertNull(bar(built(text(NotificationStatus.WaitingForGps, progress = null))))
    }

    @Test
    fun theChipSaysHowLateOrEarly_orThatSomethingIsWrong() {
        assertEquals("+7 min", chip(built(text(NotificationStatus.Minutes(7)))))
        assertEquals("-3 min", chip(built(text(NotificationStatus.Minutes(-3)))))
        assertEquals("✓", chip(built(text(NotificationStatus.Minutes(0)))))
        assertEquals("–", chip(built(text(NotificationStatus.WaitingForGps))))
        assertEquals("–", chip(built(text(NotificationStatus.NoSchedule))))
        assertEquals("!", chip(built(text(NotificationStatus.OffRoute))))
        assertEquals("!", chip(built(text(NotificationStatus.Minutes(7), TrackingProblem.NO_NETWORK))))
    }

    /** Some phones fill a chip that has no text themselves, with the title or the notification's age. */
    @Test
    fun theChipIsNeverEmpty() {
        val statuses = listOf(
            NotificationStatus.Minutes(0),
            NotificationStatus.Minutes(7),
            NotificationStatus.Minutes(-3),
            NotificationStatus.OffRoute,
            NotificationStatus.WaitingForGps,
            NotificationStatus.NoSchedule,
        )
        for (status in statuses) {
            for (problem in TrackingProblem.entries) {
                assertFalse("$status, $problem", chip(built(text(status, problem))).isNullOrBlank())
            }
        }
    }

    @Test
    fun theBadgeHasTheRouteAndTheTitleSaysWhereTheTripGoes() {
        val notification = built(text(headsign = "Downtown"), routeColor = Color.RED, routeTextColor = Color.YELLOW)
        val badge = requireNotNull(badge(notification))

        // The route is in words too, because TalkBack can't read the badge.
        assertEquals("7 Downtown · On time", title(notification))
        assertEquals(Color.RED, badgeColor(notification))
        assertEquals("rounded", Color.TRANSPARENT, badge[0, 0])
        assertTrue("the name", (0 until badge.width).any { badge[it, badge.height / 2] == Color.YELLOW })
    }

    @Test
    fun withNoHeadsignOrNoRoomInTheBadge_theTitleNamesTheRoute() {
        val noHeadsign = built(text())
        assertEquals("Route 7 · On time", title(noHeadsign))
        assertNotNull(badge(noHeadsign))

        val longName = built(text(route = "Rapid Blue", headsign = "Downtown"))
        assertEquals("Route Rapid Blue · On time", title(longName))
        assertNull(badge(longName))

        val noRoute = built(text(route = null, headsign = "Downtown"))
        assertEquals("On time", title(noRoute))
        assertNull(badge(noRoute))
    }

    /** Android cuts a title at its end, which would take the minutes. */
    @Test
    fun aLongHeadsignIsCutSoThatTheStatusStaysWhole() {
        val early = text(NotificationStatus.Minutes(-21), route = "100X", headsign = "Downtown Seattle Via Rainier Ave S")

        val english = title(built(early))
        assertTrue(english, english.startsWith("100X Downtown ") && english.endsWith("… · 21 min early"))

        for (language in listOf("en", "de", "pl", "vi", "ar")) {
            for ((widthDp, fontScale) in listOf(440 to 1f, 360 to 1f, 440 to 1.3f)) {
                val phone = phone(language, widthDp, fontScale)
                val status = phone.resources.getQuantityString(R.plurals.tracking_adherence_minutes_early, 21, 21)
                val title = title(built(early, phone = phone))
                val metrics = phone.resources.displayMetrics
                val paint = TextPaint().apply { textSize = TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_SP, 14f, metrics) }

                assertTrue("$title in $language", "100X" in title && title.endsWith(status))
                // Without the headsign it is the title older phones have, which is as long as its words.
                if ("…" in title) assertTrue("$title, $widthDp dp wide, text $fontScale", paint.measureText(title) <= (widthDp - 193) * metrics.density)
            }
        }
    }

    @Test
    fun withNoRoomForTheHeadsignTheTitleNamesTheRoute() {
        val early = text(NotificationStatus.Minutes(-21), route = "100X", headsign = "Downtown")

        assertEquals("Route 100X · 21 min early", title(built(early, phone = phone(widthDp = 360, fontScale = 2f))))
    }

    @Test
    fun aRouteWithNoColourHasTheAppsOwnBadge() {
        assertEquals(LightColors.primary.toArgb(), badgeColor(built(text(), routeTextColor = Color.RED)))
        assertEquals(DarkColors.primary.toArgb(), badgeColor(built(text(), night = true)))
    }

    @Test
    fun aShortRouteNameTakesTheIconsPlaceInTheStatusBar() {
        assertEquals(Icon.TYPE_BITMAP, built(text(route = "44X")).smallIcon.type)
        assertEquals(R.drawable.ic_tracking_notification, built(text(route = "1023")).smallIcon.resId)
        assertEquals(R.drawable.ic_tracking_notification, built(text(route = null)).smallIcon.resId)
    }

    @Test
    fun aHeadsignReadsItsOwnWayInAnArabicTitle() {
        val title = title(built(text(NotificationStatus.Minutes(7), headsign = "Mile Rd"), language = "ar"))

        assertTrue(title, title.startsWith("\u20687 Mile Rd\u2069"))
    }

    /** The title and the chip are read together, so they count in the same digits. */
    @Test
    fun theChipsDigitsAreTheTitles() {
        for (language in listOf("en", "ar", "fa", "hi")) {
            val notification = built(text(NotificationStatus.Minutes(12)), language)
            val title = notification.extras.getCharSequence(Notification.EXTRA_TITLE).toString().substringAfter("7")

            assertEquals(language, title.filter(Char::isDigit), requireNotNull(chip(notification)).filter(Char::isDigit))
        }
    }
}
