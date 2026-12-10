package org.onebusaway.vehicletracker.data

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.w3c.dom.Element
import java.io.File
import javax.xml.parsers.DocumentBuilderFactory

/**
 * Backup and device-transfer rules as committed in `src/main/res/xml`: the driver's session store
 * and offline GPS queue (`offline_fixes.jsonl`, `.tmp`, `.owner`) must stay out of cloud backup and
 * device transfers on every Android version.
 */
class BackupRulesTest {
    private fun parse(path: String): Element =
        DocumentBuilderFactory.newInstance().newDocumentBuilder()
            .parse(File(path))
            .documentElement

    private fun exclusions(parent: Element): Set<Pair<String, String>> {
        val items = parent.getElementsByTagName("exclude")
        return (0 until items.length).map { index ->
            val element = items.item(index) as Element
            element.getAttribute("domain") to element.getAttribute("path")
        }.toSet()
    }

    @Test fun `cloud backup and device transfer exclude session and offline fix files consistently`() {
        val fullBackup = exclusions(parse("src/main/res/xml/backup_rules.xml"))
        val extractionRoot = parse("src/main/res/xml/data_extraction_rules.xml")
        val cloudNodes = extractionRoot.getElementsByTagName("cloud-backup")
        val transferNodes = extractionRoot.getElementsByTagName("device-transfer")
        assertEquals(1, cloudNodes.length)
        assertEquals(1, transferNodes.length)

        val cloudBackup = exclusions(cloudNodes.item(0) as Element)
        val deviceTransfer = exclusions(transferNodes.item(0) as Element)

        val required = setOf(
            "file" to "datastore/session.preferences_pb",
            "file" to "offline_fixes.jsonl",
            "file" to "offline_fixes.jsonl.tmp",
            "file" to "offline_fixes.jsonl.owner",
        )

        assertTrue("Missing required exclusions in backup_rules.xml", fullBackup.containsAll(required))
        assertEquals("data_extraction_rules cloud-backup must stay in step with backup_rules.xml", fullBackup, cloudBackup)
        assertEquals("data_extraction_rules device-transfer must stay in step with backup_rules.xml", fullBackup, deviceTransfer)
    }
}
