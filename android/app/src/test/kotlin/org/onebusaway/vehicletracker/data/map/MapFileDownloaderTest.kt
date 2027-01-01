package org.onebusaway.vehicletracker.data.map

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import okhttp3.ConnectionSpec
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.SocketEffect
import okio.Buffer
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.BufferedReader
import java.io.File
import java.io.InputStreamReader
import java.net.InetAddress
import java.net.ServerSocket
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

/** [MapFileDownloader] against a local HTTP server, writing to a real directory. */
class MapFileDownloaderTest {
    @get:Rule val tempFolder = TemporaryFolder()

    private lateinit var server: MockWebServer
    private lateinit var dir: File
    private val file = pmtiles(size = 200_000)
    private val versions = mutableListOf<FileVersion>()
    private val progress = mutableListOf<Pair<Long, Long>>()

    @Before fun setUp() {
        server = MockWebServer().apply { start() }
        dir = tempFolder.newFolder("map")
    }

    @After fun tearDown() = server.close()

    private val part get() = File(dir, "map-1.pmtiles.part")
    private val target get() = File(dir, "map-1.pmtiles")
    private val url get() = server.url("/maps/agency.pmtiles").toString()

    private fun downloader(freeSpace: Long = Long.MAX_VALUE) = MapFileDownloader(MapFileDownloader.client(), freeSpace = { freeSpace })

    private suspend fun fetch(
        partVersion: FileVersion? = null,
        knownVersion: FileVersion? = null,
        downloader: MapFileDownloader = downloader(),
    ): FetchResult = downloader.fetch(
        FetchRequest(url, part, target, partVersion, knownVersion),
        onVersion = { versions += it },
        onProgress = { bytes, total -> progress += bytes to total },
    )

    private fun body(bytes: ByteArray) = Buffer().write(bytes)

    private fun wholeBuilder(etag: String = "\"v1\"") = MockResponse.Builder().setHeader("ETag", etag).body(body(file))

    private fun whole(etag: String = "\"v1\"") = wholeBuilder(etag).build()

    @Test fun `downloads the whole file and moves it into place`() = runTest {
        server.enqueue(whole())

        val result = fetch()

        assertEquals(FetchResult.Complete(FileVersion(etag = "\"v1\""), file.size.toLong()), result)
        assertArrayEquals(file, target.readBytes())
        assertFalse("the part file is renamed, not left behind", part.exists())
        assertEquals(listOf(FileVersion(etag = "\"v1\"")), versions)
        assertEquals(file.size.toLong() to file.size.toLong(), progress.last())
    }

    @Test fun `asks for the bytes as stored, never gzipped`() = runTest {
        server.enqueue(whole())

        fetch()

        assertEquals("identity", server.takeRequest().headers["Accept-Encoding"])
    }

    // The client is the production one: the driver's bearer token belongs to the agency's own
    // server, and the map file is on someone else's host.
    @Test fun `never sends an Authorization header, even after a redirect`() = runTest {
        server.enqueue(MockResponse.Builder().code(302).setHeader("Location", server.url("/cdn/agency.pmtiles")).build())
        server.enqueue(whole())

        val result = fetch()

        assertTrue("expected Complete, was $result", result is FetchResult.Complete)
        val first = server.takeRequest()
        val second = server.takeRequest()
        assertEquals("/cdn/agency.pmtiles", second.target)
        assertNull(first.headers["Authorization"])
        assertNull(second.headers["Authorization"])
    }

    @Test fun `carries on from a part file with Range and If-Range`() = runTest {
        part.writeBytes(file.copyOfRange(0, 50_000))
        server.enqueue(
            MockResponse.Builder().code(206)
                .setHeader("ETag", "\"v1\"")
                .setHeader("Content-Range", "bytes 50000-${file.size - 1}/${file.size}")
                .body(body(file.copyOfRange(50_000, file.size))).build(),
        )

        val result = fetch(partVersion = FileVersion(etag = "\"v1\""))

        assertEquals(FetchResult.Complete(FileVersion(etag = "\"v1\""), file.size.toLong()), result)
        assertArrayEquals(file, target.readBytes())
        val request = server.takeRequest()
        assertEquals("bytes=50000-", request.headers["Range"])
        assertEquals("\"v1\"", request.headers["If-Range"])
        val (firstBytes, total) = progress.first()
        assertTrue("progress counts the bytes already there, began at $firstBytes", firstBytes > 50_000)
        assertEquals(file.size.toLong(), total)
    }

    @Test fun `resumes on Last-Modified when the host sends no ETag`() = runTest {
        part.writeBytes(file.copyOfRange(0, 50_000))
        val stamp = "Mon, 05 Oct 2026 10:00:00 GMT"
        server.enqueue(
            MockResponse.Builder().code(206)
                .setHeader("Last-Modified", stamp)
                .setHeader("Content-Range", "bytes 50000-${file.size - 1}/${file.size}")
                .body(body(file.copyOfRange(50_000, file.size))).build(),
        )

        fetch(partVersion = FileVersion(lastModified = stamp))

        assertEquals(stamp, server.takeRequest().headers["If-Range"])
        assertArrayEquals(file, target.readBytes())
    }

    @Test fun `retains Last-Modified when the host sends an incomplete range without it`() = runTest {
        val stamp = "Mon, 05 Oct 2026 10:00:00 GMT"
        val savedVersion = FileVersion(lastModified = stamp)
        part.writeBytes(file.copyOfRange(0, 50_000))
        server.enqueue(
            MockResponse.Builder().code(206)
                .setHeader("Content-Range", "bytes 50000-99999/${file.size}")
                .body(body(file.copyOfRange(50_000, 100_000))).build(),
        )

        assertTrue(fetch(partVersion = savedVersion) is FetchResult.Failed)
        assertEquals(100_000L, part.length())
        assertEquals(stamp, server.takeRequest().headers["If-Range"])
        assertEquals(savedVersion, versions.single())

        server.enqueue(
            MockResponse.Builder().code(206)
                .setHeader("Content-Range", "bytes 100000-${file.size - 1}/${file.size}")
                .body(body(file.copyOfRange(100_000, file.size))).build(),
        )
        val result = fetch(partVersion = versions.single())

        val request = server.takeRequest()
        assertEquals("bytes=100000-", request.headers["Range"])
        assertEquals(stamp, request.headers["If-Range"])
        assertEquals(FetchResult.Complete(savedVersion, file.size.toLong()), result)
        assertArrayEquals(file, target.readBytes())
    }

    // What a host does when the file changed since the part began (If-Range no longer matches),
    // or when it does not do ranges at all: it sends the whole file. Splicing that onto the old
    // part would make a corrupt map.
    @Test fun `starts over when the host sends the whole file instead of the rest`() = runTest {
        part.writeBytes(ByteArray(50_000) { 7 })
        server.enqueue(whole(etag = "\"v2\""))

        val result = fetch(partVersion = FileVersion(etag = "\"v1\""))

        assertEquals(FetchResult.Complete(FileVersion(etag = "\"v2\""), file.size.toLong()), result)
        assertArrayEquals(file, target.readBytes())
    }

    @Test fun `starts over once when the host refuses the range`() = runTest {
        part.writeBytes(file.copyOfRange(0, 50_000))
        server.enqueue(MockResponse.Builder().code(416).build())
        server.enqueue(whole())

        val result = fetch(partVersion = FileVersion(etag = "\"v1\""))

        assertTrue("expected Complete, was $result", result is FetchResult.Complete)
        assertArrayEquals(file, target.readBytes())
        assertEquals("bytes=50000-", server.takeRequest().headers["Range"])
        assertNull("the second request asks for the whole file", server.takeRequest().headers["Range"])
    }

    @Test fun `a part from an unknown version is not resumed`() = runTest {
        part.writeBytes(ByteArray(50_000) { 7 })
        server.enqueue(whole())

        fetch(partVersion = FileVersion())

        assertNull(server.takeRequest().headers["Range"])
        assertArrayEquals(file, target.readBytes())
    }

    @Test fun `a cut connection keeps the part, and the next try carries on from it`() = runTest {
        server.enqueue(wholeBuilder().onResponseBody(SocketEffect.CloseSocket()).build())

        val cut = fetch()

        assertEquals(FetchResult.Failed(MapFailure.NETWORK), cut)
        assertFalse(target.exists())
        val kept = part.length()
        assertTrue("expected part of the file, had $kept bytes", kept in (HEADER_BYTES.toLong() + 1) until file.size.toLong())

        server.enqueue(
            MockResponse.Builder().code(206)
                .setHeader("ETag", "\"v1\"")
                .setHeader("Content-Range", "bytes $kept-${file.size - 1}/${file.size}")
                .body(body(file.copyOfRange(kept.toInt(), file.size))).build(),
        )
        val resumed = fetch(partVersion = versions.single())

        assertTrue("expected Complete, was $resumed", resumed is FetchResult.Complete)
        assertArrayEquals(file, target.readBytes())
    }

    @Test fun `cancelling leaves a part to carry on from`() = runTest {
        server.enqueue(wholeBuilder().throttleBody(16_384, 50, TimeUnit.MILLISECONDS).build())
        val someArrived = CompletableDeferred<Unit>()
        val downloader = downloader()

        withContext(Dispatchers.Default) {
            val job = launch {
                downloader.fetch(
                    FetchRequest(url, part, target, null, null),
                    onVersion = {},
                    onProgress = { bytes, _ -> if (bytes >= 32_768) someArrived.complete(Unit) },
                )
            }
            withTimeout(10_000) { someArrived.await() }
            job.cancel()
            job.join()
        }

        assertFalse(target.exists())
        assertTrue("expected the bytes so far, had ${part.length()}", part.length() >= 32_768)
    }

    @Test fun `cancelling mid-stream stops at once instead of waiting for a stalled server or reporting a network failure`() = runTest {
        val sentChunk = 32_768
        val started = CompletableDeferred<Unit>()
        val releaseServer = CountDownLatch(1)
        var result: FetchResult? = null
        var cancelled = false
        val loopback = InetAddress.getByName("127.0.0.1")
        ServerSocket(0, 1, loopback).use { stalledServer ->
            val handler = Thread {
                try {
                    stalledServer.accept().use { socket ->
                        val reader = BufferedReader(InputStreamReader(socket.getInputStream()))
                        while (!reader.readLine().isNullOrEmpty()) {
                            // Consume request headers before sending response headers.
                        }
                        val out = socket.getOutputStream()
                        val headers = "HTTP/1.1 200 OK\r\nContent-Length: ${file.size}\r\nETag: \"v1\"\r\nConnection: close\r\n\r\n"
                        out.write(headers.toByteArray(Charsets.US_ASCII))
                        out.write(file, 0, sentChunk)
                        out.flush()
                        releaseServer.await(15, TimeUnit.SECONDS)
                    }
                } catch (_: Exception) {
                    // Closed once the test ends.
                }
            }.apply {
                isDaemon = true
                start()
            }

            val downloader = downloader()
            val stalledUrl = "http://127.0.0.1:${stalledServer.localPort}/maps/agency.pmtiles"
            try {
                withContext(Dispatchers.Default) {
                    val job = launch {
                        try {
                            result = downloader.fetch(
                                FetchRequest(stalledUrl, part, target, null, null),
                                onVersion = {},
                                onProgress = { bytes, _ -> if (bytes >= sentChunk) started.complete(Unit) },
                            )
                        } catch (e: CancellationException) {
                            cancelled = true
                            throw e
                        }
                    }
                    withTimeout(5_000) { started.await() }
                    withTimeout(5_000) { job.cancelAndJoin() }
                }
            } finally {
                releaseServer.countDown()
                handler.join(5_000)
            }
        }

        assertNull("must not turn cancellation into $result", result)
        assertTrue("expected CancellationException", cancelled)
        assertFalse(target.exists())
        assertTrue("expected partial bytes to remain, had ${part.length()}", part.length() >= sentChunk)
    }

    @Test fun `stops before writing anything when the phone has too little space`() = runTest {
        server.enqueue(whole())

        val result = fetch(downloader = downloader(freeSpace = file.size + SPACE_TO_SPARE - 1))

        assertEquals("with the space it needs, the file and some to spare", FetchResult.Failed(MapFailure.NO_SPACE, FileVersion(etag = "\"v1\""), file.size + SPACE_TO_SPARE), result)
        assertFalse(part.exists())
        assertTrue(versions.isEmpty())
    }

    @Test fun `too little room for the rest of a resumed file says the space the rest needs`() = runTest {
        part.writeBytes(file.copyOfRange(0, 150_000))
        server.enqueue(
            MockResponse.Builder().code(206)
                .setHeader("ETag", "\"v1\"")
                .setHeader("Content-Range", "bytes 150000-${file.size - 1}/${file.size}")
                .body(body(file.copyOfRange(150_000, file.size))).build(),
        )

        val result = fetch(partVersion = FileVersion(etag = "\"v1\""), downloader = downloader(freeSpace = SPACE_TO_SPARE))

        assertEquals(FetchResult.Failed(MapFailure.NO_SPACE, FileVersion(etag = "\"v1\""), file.size - 150_000 + SPACE_TO_SPARE), result)
    }

    @Test fun `room for the rest of a resumed file is enough`() = runTest {
        part.writeBytes(file.copyOfRange(0, 150_000))
        server.enqueue(
            MockResponse.Builder().code(206)
                .setHeader("ETag", "\"v1\"")
                .setHeader("Content-Range", "bytes 150000-${file.size - 1}/${file.size}")
                .body(body(file.copyOfRange(150_000, file.size))).build(),
        )

        val result = fetch(partVersion = FileVersion(etag = "\"v1\""), downloader = downloader(freeSpace = 50_000 + SPACE_TO_SPARE))

        assertTrue("expected Complete, was $result", result is FetchResult.Complete)
    }

    @Test fun `a response that is not a map file is refused after its first bytes`() = runTest {
        server.enqueue(MockResponse.Builder().setHeader("ETag", "\"page\"").body("<!doctype html><html>Not found</html>").build())

        val result = fetch()

        assertEquals(FetchResult.Failed(MapFailure.INVALID_FILE, FileVersion(etag = "\"page\"")), result)
        assertFalse(part.exists())
        assertFalse(target.exists())
        assertTrue("nothing recorded for a file never written", versions.isEmpty())
    }

    @Test fun `a raster map file is refused`() = runTest {
        server.enqueue(MockResponse.Builder().body(body(pmtiles(size = 4096, tileType = 2))).build())

        val result = fetch()

        assertTrue("expected INVALID_FILE, was $result", result is FetchResult.Failed && result.reason == MapFailure.INVALID_FILE)
        assertFalse(part.exists())
        assertFalse(target.exists())
    }

    // The host's length and the bytes agree, so only the file's own header can tell it was cut
    // short when it was uploaded.
    @Test fun `a file shorter than its own header says is refused`() = runTest {
        server.enqueue(MockResponse.Builder().body(body(file.copyOfRange(0, 150_000))).build())

        val result = fetch()

        assertTrue("expected INVALID_FILE, was $result", result is FetchResult.Failed && result.reason == MapFailure.INVALID_FILE)
        assertFalse(part.exists())
        assertFalse(target.exists())
    }

    @Test fun `the host still has the version here, so nothing is downloaded`() = runTest {
        server.enqueue(MockResponse.Builder().code(304).build())

        val result = fetch(knownVersion = FileVersion(etag = "\"v1\""))

        assertEquals(FetchResult.Unchanged, result)
        assertEquals("\"v1\"", server.takeRequest().headers["If-None-Match"])
        assertFalse(target.exists())
    }

    @Test fun `asks If-Modified-Since when all it has is a date`() = runTest {
        server.enqueue(MockResponse.Builder().code(304).build())
        val stamp = "Mon, 05 Oct 2026 10:00:00 GMT"

        fetch(knownVersion = FileVersion(lastModified = stamp))

        val request = server.takeRequest()
        assertEquals(stamp, request.headers["If-Modified-Since"])
        assertNull(request.headers["If-None-Match"])
    }

    // Some hosts send 200 whatever the request says. Without this, every phone would download the
    // whole map again at every daily check.
    @Test fun `a host that ignores the condition is caught by its ETag`() = runTest {
        server.enqueue(whole(etag = "\"v1\""))

        val result = fetch(knownVersion = FileVersion(etag = "\"v1\""))

        assertEquals(FetchResult.Unchanged, result)
        assertFalse(part.exists())
        assertFalse(target.exists())
    }

    @Test fun `a newer version is downloaded`() = runTest {
        server.enqueue(whole(etag = "\"v2\""))

        val result = fetch(knownVersion = FileVersion(etag = "\"v1\""))

        assertEquals(FetchResult.Complete(FileVersion(etag = "\"v2\""), file.size.toLong()), result)
    }

    @Test fun `a server error is a network failure`() = runTest {
        server.enqueue(MockResponse.Builder().code(503).build())

        assertEquals(FetchResult.Failed(MapFailure.NETWORK, FileVersion()), fetch())
    }

    @Test fun `no server is a network failure`() = runTest {
        server.close()

        assertEquals(FetchResult.Failed(MapFailure.NETWORK), fetch())
    }

    // A release build refuses plain http to every host, and OkHttp throws before it connects. The
    // JVM refuses nothing, so a client without cleartext stands in: it fails in the same spot, with
    // the same exception.
    @Test fun `plain http the phone refuses is not a network failure`() = runTest {
        val noCleartext = MapFileDownloader.client().newBuilder().connectionSpecs(listOf(ConnectionSpec.MODERN_TLS)).build()

        val result = fetch(downloader = MapFileDownloader(noCleartext, freeSpace = { Long.MAX_VALUE }))

        assertEquals(FetchResult.Failed(MapFailure.CLEARTEXT_BLOCKED), result)
        assertEquals("refused before it connects", 0, server.requestCount)
    }
}

/** [headerMatchesLength], the check that keeps a truncated file from ever being opened. */
class PmtilesHeaderTest {
    @get:Rule val tempFolder = TemporaryFolder()

    private fun check(bytes: ByteArray) = headerMatchesLength(tempFolder.newFile().apply { writeBytes(bytes) })

    @Test fun `a whole file passes`() = assertTrue(check(pmtiles()))

    @Test fun `a file cut short fails`() = assertFalse(check(pmtiles().copyOfRange(0, 4000)))

    @Test fun `bytes past the last section fail`() = assertFalse(check(pmtiles() + ByteArray(10)))

    @Test fun `a file shorter than the header fails`() = assertFalse(check(pmtiles().copyOfRange(0, HEADER_BYTES - 1)))

    @Test fun `another version fails`() = assertFalse(check(pmtiles().also { it[7] = 2 }))

    @Test fun `another format fails`() = assertFalse(check(pmtiles().also { it[0] = 'X'.code.toByte() }))

    @Test fun `raster tiles fail`() = assertFalse(check(pmtiles(tileType = 2)))

    @Test fun `a root directory inside the header fails`() = assertFalse(
        check(pmtiles().also { java.nio.ByteBuffer.wrap(it).order(java.nio.ByteOrder.LITTLE_ENDIAN).putLong(8, 100) }),
    )

    @Test fun `a negative length fails`() = assertFalse(
        check(pmtiles().also { java.nio.ByteBuffer.wrap(it).order(java.nio.ByteOrder.LITTLE_ENDIAN).putLong(48, -1) }),
    )

    @Test fun `an overflowing section offset and size fail`() {
        assertFalse(
            check(
                pmtiles().also {
                    java.nio.ByteBuffer.wrap(it).order(java.nio.ByteOrder.LITTLE_ENDIAN)
                        .putLong(24, Long.MAX_VALUE)
                        .putLong(32, 100)
                },
            ),
        )
        assertFalse(
            check(
                pmtiles().also {
                    java.nio.ByteBuffer.wrap(it).order(java.nio.ByteOrder.LITTLE_ENDIAN)
                        .putLong(40, 1L shl 62)
                        .putLong(48, 1L shl 62)
                },
            ),
        )
    }
}
