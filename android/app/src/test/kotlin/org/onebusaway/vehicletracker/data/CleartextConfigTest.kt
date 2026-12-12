package org.onebusaway.vehicletracker.data

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.w3c.dom.Element
import java.io.File
import javax.xml.parsers.DocumentBuilderFactory

/**
 * Cleartext (plain HTTP) network policy as committed in the manifests and debug security config:
 * release builds must disable `usesCleartextTraffic` so even Android 8.0–8.1 (API 26–27) blocks
 * cleartext globally, and debug/benchmark builds may permit it only for the local loopback hosts.
 */
class CleartextConfigTest {
    private val androidNs = "http://schemas.android.com/apk/res/android"

    private fun parse(path: String): Element =
        DocumentBuilderFactory.newInstance().apply { isNamespaceAware = true }
            .newDocumentBuilder()
            .parse(File(path))
            .documentElement

    private fun elements(parent: Element, tag: String): List<Element> {
        val list = parent.getElementsByTagName(tag)
        return (0 until list.length).map { list.item(it) as Element }
    }

    @Test fun `release manifest disables cleartext traffic for every supported API level`() {
        val manifest = parse("src/main/AndroidManifest.xml")
        val app = elements(manifest, "application").single()
        assertEquals("false", app.getAttributeNS(androidNs, "usesCleartextTraffic"))
        assertFalse(
            "Main manifest must not attach a release networkSecurityConfig that weakens usesCleartextTraffic",
            app.hasAttributeNS(androidNs, "networkSecurityConfig"),
        )
    }

    @Test fun `debug network security config denies cleartext except local dev hosts`() {
        val debugManifest = parse("src/debug/AndroidManifest.xml")
        val app = elements(debugManifest, "application").single()
        assertEquals("@xml/network_security_config", app.getAttributeNS(androidNs, "networkSecurityConfig"))

        val debugConfig = parse("src/debug/res/xml/network_security_config.xml")
        val baseConfigs = elements(debugConfig, "base-config")
        assertEquals(1, baseConfigs.size)
        assertEquals("false", baseConfigs.single().getAttribute("cleartextTrafficPermitted"))

        val allowed = elements(debugConfig, "domain-config")
            .filter { it.getAttribute("cleartextTrafficPermitted") == "true" }
            .flatMap { elements(it, "domain") }
        assertTrue(
            "Debug cleartext exemptions must not include subdomains",
            allowed.all { it.getAttribute("includeSubdomains") == "false" },
        )
        assertEquals(
            setOf("10.0.2.2", "localhost", "127.0.0.1"),
            allowed.map { it.textContent.trim() }.toSet(),
        )
    }
}
