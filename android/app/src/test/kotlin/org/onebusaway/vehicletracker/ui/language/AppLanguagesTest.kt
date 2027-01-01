package org.onebusaway.vehicletracker.ui.language

import android.os.Build
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.Locale

/**
 * The Language row on the first welcome screen and in Help: which language it names, how the list names each of the
 * app's languages, and what a tap does on each version of Android.
 */
class AppLanguagesTest {
    private fun locales(vararg tags: String) = tags.map(Locale::forLanguageTag)

    // --- The language the row names ---

    @Test fun `the row names English for a phone in English`() {
        assertEquals("en", shownLanguage(locales("en-US"), locales("en")).toLanguageTag())
    }

    @Test fun `a phone language the app lacks shows English, the app's own strings`() {
        assertEquals("en", shownLanguage(locales("fr-FR"), locales("en")).toLanguageTag())
        assertEquals("en", shownLanguage(locales("fr-FR"), locales("hi", "es")).toLanguageTag())
    }

    @Test fun `the phone's first language the app has is the one shown, as Android picks strings`() {
        assertEquals("hi", shownLanguage(locales("fr-FR", "hi-IN", "en-US"), locales("en", "hi")).toLanguageTag())
    }

    @Test fun `a language the app has for one region is shown for the same language elsewhere`() {
        assertEquals("pt-BR", shownLanguage(locales("pt-PT"), locales("en", "pt-BR")).toLanguageTag())
    }

    @Test fun `the language itself is preferred over another region of it`() {
        // A debug build has English and its accented pseudolocale; a phone in British English gets plain English.
        assertEquals("en", shownLanguage(locales("en-GB"), locales("en", "en-XA", "ar-XB")).toLanguageTag())
        assertEquals("en", shownLanguage(locales("en-GB"), locales("en-XA", "en")).toLanguageTag())
        assertEquals("en-XA", shownLanguage(locales("en-XA"), locales("en", "en-XA", "ar-XB")).toLanguageTag())
    }

    @Test fun `Chinese in one script is never shown for a phone in the other`() {
        assertEquals("zh-Hant", shownLanguage(locales("zh-Hant-TW"), locales("en", "zh-Hans", "zh-Hant")).toLanguageTag())
        assertEquals("zh-Hans", shownLanguage(locales("zh-Hans-CN"), locales("en", "zh-Hans", "zh-Hant")).toLanguageTag())
    }

    @Test fun `regional Chinese locale tags match the corresponding script without a script subtag`() {
        val available = locales("en", "zh-Hans", "zh-Hant")
        for (region in listOf("TW", "HK", "MO", "US")) {
            assertEquals(region, "zh-Hant", shownLanguage(locales("zh-$region"), available).toLanguageTag())
        }
        for (tag in listOf("zh", "zh-CN", "zh-SG", "zh-Hans-TW")) {
            assertEquals(tag, "zh-Hans", shownLanguage(locales(tag), available).toLanguageTag())
        }
        assertEquals("en", shownLanguage(locales("zh-TW"), locales("en", "zh-Hans")).toLanguageTag())
    }

    // --- How the list names each language ---

    // Android names its Punjabi with the script, pa-Guru-IN, and shows the app's values-pa strings for it, as a folder
    // with no script is taken to be in the language's usual one. The row has to say the same.
    @Test fun `a phone in Punjabi, which Android names with its script, is shown Punjabi`() {
        val available = locales("en", "pa", "hi")
        assertEquals("pa", shownLanguage(locales("pa-Guru-IN"), available).toLanguageTag())
        assertEquals("pa", shownLanguage(locales("pa-IN"), available).toLanguageTag())
        assertEquals("Punjabi in another script is not the app's", "en", shownLanguage(locales("pa-Arab-PK"), available).toLanguageTag())
        assertEquals("nor Hindi in Latin letters", "en", shownLanguage(locales("hi-Latn-IN"), available).toLanguageTag())
    }

    @Test fun `English is named once, as it is the same in English`() {
        assertEquals(AppLanguage("en", "English", null), appLanguage(Locale.ENGLISH))
    }

    @Test fun `another language is named in its own script, with its English name under it`() {
        val hindi = appLanguage(Locale.forLanguageTag("hi"))

        assertEquals("hi", hindi.tag)
        assertEquals("Hindi", hindi.englishName)
        assertTrue("in Devanagari: ${hindi.ownName}", hindi.ownName.all { Character.UnicodeBlock.of(it) == Character.UnicodeBlock.DEVANAGARI })
    }

    @Test fun `a name that starts in lower case in its language starts in upper case on its own line`() {
        assertEquals(AppLanguage("es", "Español", "Spanish"), appLanguage(Locale.forLanguageTag("es")))
    }

    @Test fun `the list puts the language shown first, then the rest by their English names`() {
        val list = languageChoices(locales("en", "sw", "hi", "es"), shown = Locale.forLanguageTag("hi"))

        assertEquals(listOf("hi", "en", "es", "sw"), list.map { it.tag })
    }

    @Test fun `an app with one language lists that one`() {
        assertEquals(listOf(AppLanguage("en", "English", null)), languageChoices(locales("en"), shown = Locale.ENGLISH))
    }

    // --- What a tap does ---

    private class FakeSettings(override var followsPhone: Boolean = false) : LanguageSettings {
        val set = mutableListOf<String>()
        var opened = 0
        var followed = 0

        override fun setAppLanguage(tag: String) {
            set += tag
            followsPhone = false
        }

        override fun followPhone() {
            followed++
            followsPhone = true
        }

        override fun openPhoneLanguageSettings() {
            opened++
        }
    }

    @Test fun `on Android 13 and up the row opens the app's own list, and a choice goes to the locale manager`() {
        val settings = FakeSettings()
        val row = LanguageRowController(Build.VERSION_CODES.TIRAMISU, settings)

        assertTrue("the list opens", row.tap())
        assertEquals("the phone's settings stay shut", 0, settings.opened)

        row.choose("hi", shown = "en")

        assertEquals(listOf("hi"), settings.set)
    }

    @Test fun `choosing the language already shown changes nothing`() {
        val settings = FakeSettings()

        LanguageRowController(Build.VERSION_CODES.TIRAMISU, settings).choose("en", shown = "en")

        assertEquals(emptyList<String>(), settings.set)
    }

    @Test fun `on Android 8 to 12 the row opens the phone's language settings, with no list`() {
        for (sdk in Build.VERSION_CODES.O..Build.VERSION_CODES.S_V2) {
            val settings = FakeSettings()
            val row = LanguageRowController(sdk, settings)

            assertFalse("no list on $sdk", row.tap())
            assertEquals("the phone's settings open on $sdk", 1, settings.opened)
            assertTrue("and the row says so on $sdk", row.opensPhoneSettings)
        }
    }

    @Test fun `below Android 13 a choice never reaches the locale manager, which those versions lack`() {
        val settings = FakeSettings()

        LanguageRowController(Build.VERSION_CODES.S_V2, settings).choose("hi", shown = "en")

        assertEquals(emptyList<String>(), settings.set)
    }

    // --- System default (Aaron on #517) ---

    @Test fun `System default has an app set to a language of its own follow the phone again`() {
        val settings = FakeSettings(followsPhone = false)
        val row = LanguageRowController(Build.VERSION_CODES.TIRAMISU, settings)
        assertFalse("a language of its own is the one marked", row.followsPhone)

        row.chooseSystemDefault()

        assertEquals(1, settings.followed)
        assertTrue(row.followsPhone)
    }

    @Test fun `System default leaves an app already following the phone as it is`() {
        val settings = FakeSettings(followsPhone = true)

        LanguageRowController(Build.VERSION_CODES.TIRAMISU, settings).chooseSystemDefault()

        assertEquals(0, settings.followed)
    }

    @Test fun `choosing the language shown sets it for an app that follows the phone`() {
        val settings = FakeSettings(followsPhone = true)

        LanguageRowController(Build.VERSION_CODES.TIRAMISU, settings).choose("en", shown = "en")

        assertEquals("so it stays when the phone's language changes", listOf("en"), settings.set)
    }

    @Test fun `below Android 13 System default is never marked and never reaches the locale manager`() {
        // The phone is followed, as it always is below 13: only the version keeps the row from being marked or used.
        val settings = FakeSettings(followsPhone = true)
        val row = LanguageRowController(Build.VERSION_CODES.S_V2, settings)

        row.chooseSystemDefault()

        assertFalse(row.followsPhone)
        assertEquals(0, settings.followed)
    }

    @Test fun `on Android 13 and up the row has no note about the phone's settings`() {
        assertFalse(LanguageRowController(Build.VERSION_CODES.TIRAMISU, FakeSettings()).opensPhoneSettings)
    }
}
