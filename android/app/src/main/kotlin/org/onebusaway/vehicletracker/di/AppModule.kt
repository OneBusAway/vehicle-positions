package org.onebusaway.vehicletracker.di

import android.content.Context
import android.os.SystemClock
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.android.qualifiers.ApplicationContext
import dagger.hilt.components.SingletonComponent
import java.io.File
import java.time.Duration
import java.time.ZoneId
import javax.inject.Qualifier
import javax.inject.Singleton
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.launchIn
import kotlinx.coroutines.flow.onEach
import kotlinx.coroutines.runBlocking
import org.onebusaway.vehicletracker.R
import org.onebusaway.vehicletracker.data.AppLog
import org.onebusaway.vehicletracker.data.DataStoreDriverFlagsStore
import org.onebusaway.vehicletracker.data.DataStoreLocationNoticeStore
import org.onebusaway.vehicletracker.data.DataStoreTripSettingsStore
import org.onebusaway.vehicletracker.data.DataStoreTripStateStore
import org.onebusaway.vehicletracker.data.DataStoreVehiclePrefsStore
import org.onebusaway.vehicletracker.data.DriverFlagsStore
import org.onebusaway.vehicletracker.data.EncryptedSessionStore
import org.onebusaway.vehicletracker.data.FileOfflineFixQueue
import org.onebusaway.vehicletracker.data.FileTripGeometryStore
import org.onebusaway.vehicletracker.data.KeptTripEnds
import org.onebusaway.vehicletracker.data.KeystoreCryptor
import org.onebusaway.vehicletracker.data.LocationNoticeStore
import org.onebusaway.vehicletracker.data.ManagedServerSource
import org.onebusaway.vehicletracker.data.MyTripsRepository
import org.onebusaway.vehicletracker.data.MyTripsSource
import org.onebusaway.vehicletracker.data.OfflineFixQueue
import org.onebusaway.vehicletracker.data.PasswordChanger
import org.onebusaway.vehicletracker.data.PasswordRepository
import org.onebusaway.vehicletracker.data.PrivacyPolicySource
import org.onebusaway.vehicletracker.data.RestrictionsManagedServerSource
import org.onebusaway.vehicletracker.data.Session
import org.onebusaway.vehicletracker.data.SessionStore
import org.onebusaway.vehicletracker.data.TrackerPrivacyPolicy
import org.onebusaway.vehicletracker.data.TripGeometryStore
import org.onebusaway.vehicletracker.data.TripRepository
import org.onebusaway.vehicletracker.data.TripSettingsStore
import org.onebusaway.vehicletracker.data.TripStateStore
import org.onebusaway.vehicletracker.data.VehiclePrefsStore
import org.onebusaway.vehicletracker.data.api.ApiFactory
import org.onebusaway.vehicletracker.data.api.BoundApi
import org.onebusaway.vehicletracker.data.api.BoundApiProvider
import org.onebusaway.vehicletracker.data.api.RefreshTokens
import org.onebusaway.vehicletracker.data.api.TokenRefresher
import org.onebusaway.vehicletracker.data.api.TrackerApi
import org.onebusaway.vehicletracker.data.api.TrackerApiProvider
import org.onebusaway.vehicletracker.data.driverFlagsDataStore
import org.onebusaway.vehicletracker.data.isDebuggable
import org.onebusaway.vehicletracker.data.locationNoticeDataStore
import org.onebusaway.vehicletracker.data.map.MapFileDownloader
import org.onebusaway.vehicletracker.data.map.MapFileFetcher
import org.onebusaway.vehicletracker.data.map.MapFileSource
import org.onebusaway.vehicletracker.data.map.MapFileStore
import org.onebusaway.vehicletracker.data.map.MapRepository
import org.onebusaway.vehicletracker.data.map.MapServer
import org.onebusaway.vehicletracker.data.map.OfflineMapSource
import org.onebusaway.vehicletracker.data.map.TrackerMapServer
import org.onebusaway.vehicletracker.data.offlineQueueAccount
import org.onebusaway.vehicletracker.data.presetServerOf
import org.onebusaway.vehicletracker.data.sameServer
import org.onebusaway.vehicletracker.data.sessionDataStore
import org.onebusaway.vehicletracker.data.tripSettingsDataStore
import org.onebusaway.vehicletracker.data.tripStateDataStore
import org.onebusaway.vehicletracker.data.vehiclePrefsDataStore
import org.onebusaway.vehicletracker.service.RestartTracking
import org.onebusaway.vehicletracker.service.ResumeNotifier
import org.onebusaway.vehicletracker.service.ServiceController
import org.onebusaway.vehicletracker.service.ServiceControllerImpl
import org.onebusaway.vehicletracker.service.TrackingNotification
import org.onebusaway.vehicletracker.service.appInFront
import org.onebusaway.vehicletracker.service.canReportInBackground
import org.onebusaway.vehicletracker.ui.theme.ThemeController
import org.onebusaway.vehicletracker.ui.theme.themeController

/** Qualifies the injected `() -> Long` clock lambda (epoch seconds) so the binding is unambiguous. */
@Qualifier
@Retention(AnnotationRetention.BINARY)
annotation class EpochSecondsClock

/**
 * Qualifies the injected `() -> Long` clock that counts milliseconds since boot. Unlike the wall
 * clock it never jumps, so it is the one to measure intervals with.
 */
@Qualifier
@Retention(AnnotationRetention.BINARY)
annotation class ElapsedMillisClock

/** Qualifies how long launch waits for a restarting tracking service to announce itself. */
@Qualifier
@Retention(AnnotationRetention.BINARY)
annotation class ServiceAnnounceGrace

/** Qualifies the server an agency built into its own app (`-PdefaultServerUrl`), or null when there is none. */
@Qualifier
@Retention(AnnotationRetention.BINARY)
annotation class DefaultServerUrl

/** Qualifies whether this is a debug build, whose network config lets plain http reach the developer's machine. */
@Qualifier
@Retention(AnnotationRetention.BINARY)
annotation class DebugBuild

/**
 * Keeps an atomic `@Volatile` snapshot of the current [Session] in sync with [SessionStore], so
 * [TrackerApi] calls and OkHttp interceptors can read it synchronously. The [TrackerApi] instance
 * is rebuilt only when the server URL changes, and each client looks up tokens only for its own
 * server URL.
 *
 * The cache is normally kept fresh by [scope] collecting [SessionStore.session] in the
 * background. On a cold start — or right after signing in from a signed-out cache before the
 * collector emits — [activeSession] reads from [sessionStore] synchronously so calls
 * immediately after login target the new session instead of the previous server or an empty URL.
 *
 * It also caches when the token is due a refresh. The cache only says which token to send and
 * when a refresh may be due: refreshing is [TokenRefresher]'s, which decides from the store rather
 * than this copy, because the copy can lag a save.
 */
class ApiHolder(private val sessionStore: SessionStore, scope: CoroutineScope, clock: () -> Long) {
    @Volatile private var cached: Session? = null
    private var collectorGeneration = 0L
    private val seedLock = Any()
    private val cacheLock = Any()
    private val apiLock = Any()
    private var cachedApi: BoundApi? = null
    private var cachedAccountApi: AccountBoundApi? = null

    private data class AccountBoundApi(val serverUrl: String, val account: String, val api: TrackerApi)

    // The refresher calls the server through apiFactory, which is built just below and long before
    // any request can need a refresh.
    private val refresher = TokenRefresher(sessionStore, clock, cachedRefreshDueAt = { cached?.refreshDueAtEpochSec }) { url ->
        apiFactory.createRefreshApi(url)
    }

    val apiFactory: ApiFactory = ApiFactory.forServerAccounts(refresher, ::tokenFor)

    /** For a request that names the refresh token in its body, as the password change does. */
    val refreshTokens: RefreshTokens get() = refresher

    init {
        sessionStore.session
            .onEach { session ->
                synchronized(cacheLock) {
                    cached = session
                    collectorGeneration++
                }
            }
            .launchIn(scope)
    }

    /**
     * Reads [requestServerUrl]'s token. When [expectedAccount] is set, always verifies against
     * [sessionStore] (never a lagging [cached] copy) so a same-server account switch never hands
     * the new driver's token to a prior account's captured upload.
     */
    private fun tokenFor(requestServerUrl: String, expectedAccount: String? = null): String? {
        if (expectedAccount != null) {
            val stored = readSession() ?: return null
            if (!sameServer(stored.serverUrl, requestServerUrl)) return null
            val url = stored.serverUrl ?: return null
            val email = stored.email ?: return null
            if (offlineQueueAccount(url, email) != expectedAccount) return null
            return stored.token
        }
        val current = cached
        if (current != null && sameServer(current.serverUrl, requestServerUrl) && current.token != null) {
            return current.token
        }
        return readSession()?.takeIf { stored -> sameServer(stored.serverUrl, requestServerUrl) }?.token
    }

    /**
     * Blocks (briefly — [SessionStore.session] reads from an already-warm in-memory DataStore
     * cache) on cold start before the collector in [init] has emitted, or while [cached] still
     * reflects a signed-out state (`token == null`). Never throws: a store read failure leaves the
     * cache empty, which [api] reports as a normal, catchable failure rather than a crash.
     */
    private fun activeSession(): Session {
        cached?.takeIf { it.token != null }?.let { return it }
        synchronized(seedLock) {
            val nowCached = cached
            if (nowCached != null && nowCached.token != null) return nowCached
            val generation = synchronized(cacheLock) { collectorGeneration }
            val loaded = readSession()
            val next = when {
                nowCached != null && loaded?.token == null -> nowCached
                else -> loaded ?: Session(null, null, null)
            }
            return synchronized(cacheLock) {
                if (collectorGeneration != generation) cached ?: next
                else next.also { cached = it }
            }
        }
    }

    private fun readSession(): Session? =
        runCatching { runBlocking { sessionStore.session.first() } }.getOrNull()

    /**
     * Returns a [TrackerApi] bound to the current server URL. Throws only when the URL is
     * genuinely absent (never logged in / no session persisted) — callers are expected to invoke
     * this from within their own try/catch (as [org.onebusaway.vehicletracker.data.VehicleRepository]
     * and [org.onebusaway.vehicletracker.data.TripRepository] do) so that case surfaces as
     * `Result.failure` rather than an uncaught exception.
     */
    fun api(): TrackerApi = apiFor(activeSession().serverUrl.orEmpty())

    /**
     * [api] with the server URL it sends to, read once so the two agree, or null with no server. Once signed in, the URL
     * follows the session collector a moment behind it, so a caller that must ask a given server checks it is this one.
     */
    fun boundApi(): BoundApi? {
        val url = activeSession().serverUrl ?: return null
        return BoundApi(url, apiFor(url))
    }

    /**
     * [boundApi] whose HTTP client rejects any token lookup or refresh once [sessionStore] leaves
     * [expectedAccount], even when the next driver signs in on the same server.
     */
    fun boundApiForAccount(expectedAccount: String): BoundApi? {
        val stored = readSession() ?: return null
        val url = stored.serverUrl ?: return null
        val email = stored.email ?: return null
        if (stored.token == null || offlineQueueAccount(url, email) != expectedAccount) return null
        return BoundApi(url, apiForAccount(url, expectedAccount))
    }

    private fun apiFor(url: String): TrackerApi = synchronized(apiLock) {
        val existing = cachedApi
        if (existing != null && existing.serverUrl == url) return existing.api
        return apiFactory.create(url).also { cachedApi = BoundApi(url, it) }
    }

    private fun apiForAccount(url: String, expectedAccount: String): TrackerApi = synchronized(apiLock) {
        val existing = cachedAccountApi
        if (existing != null && existing.serverUrl == url && existing.account == expectedAccount) {
            return existing.api
        }
        return apiFactory.createForAccount(url, expectedAccount).also {
            cachedAccountApi = AccountBoundApi(url, expectedAccount, it)
        }
    }
}

@Module
@InstallIn(SingletonComponent::class)
object AppModule {
    @Provides
    @Singleton
    fun provideCoroutineScope(): CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    @Provides
    @Singleton
    fun provideSessionStore(@ApplicationContext context: Context): SessionStore =
        EncryptedSessionStore(context.sessionDataStore, KeystoreCryptor())

    @Provides
    @Singleton
    fun provideTripStateStore(@ApplicationContext context: Context, zone: ZoneId, @EpochSecondsClock clock: () -> Long): TripStateStore =
        DataStoreTripStateStore(context.tripStateDataStore, zone, clock)

    @Provides
    @Singleton
    fun provideTripGeometryStore(@ApplicationContext context: Context): TripGeometryStore =
        FileTripGeometryStore(File(context.filesDir, "active_trip_geometry.json"))

    /**
     * Kept in `filesDir` for upgrade continuity; `backup_rules.xml` and `data_extraction_rules.xml`
     * exclude `offline_fixes.jsonl` and its `.tmp`/`.owner` siblings so offline GPS history stays
     * on this device.
     */
    @Provides
    @Singleton
    fun provideOfflineFixQueue(@ApplicationContext context: Context): OfflineFixQueue =
        FileOfflineFixQueue(File(context.filesDir, "offline_fixes.jsonl"))

    @Provides
    @Singleton
    fun provideVehiclePrefsStore(@ApplicationContext context: Context): VehiclePrefsStore =
        DataStoreVehiclePrefsStore(context.vehiclePrefsDataStore)

    @Provides
    @Singleton
    fun provideTripSettingsStore(@ApplicationContext context: Context): TripSettingsStore =
        DataStoreTripSettingsStore(context.tripSettingsDataStore)

    @Provides
    @Singleton
    fun provideLocationNoticeStore(@ApplicationContext context: Context): LocationNoticeStore =
        DataStoreLocationNoticeStore(context.locationNoticeDataStore)

    @Provides
    @Singleton
    fun provideDriverFlagsStore(@ApplicationContext context: Context): DriverFlagsStore =
        DataStoreDriverFlagsStore(context.driverFlagsDataStore)

    /** The build checks it is https; one the app still can't use, such as one with user info, is ignored. */
    @Provides
    @DefaultServerUrl
    fun provideDefaultServerUrl(@ApplicationContext context: Context): String? {
        val built = context.getString(R.string.default_server_url)
        if (built.isEmpty()) return null
        val server = presetServerOf(built, context.isDebuggable)
        if (server == null) AppLog.w("DefaultServerUrl", "Ignoring the built-in defaultServerUrl: not an address the app may use.")
        return server?.toString()
    }

    @Provides
    @DebugBuild
    fun provideDebugBuild(@ApplicationContext context: Context): Boolean = context.isDebuggable

    @Provides
    fun provideManagedServerSource(@ApplicationContext context: Context): ManagedServerSource =
        RestrictionsManagedServerSource(context)

    @Provides
    @Singleton
    fun provideApiHolder(
        sessionStore: SessionStore,
        scope: CoroutineScope,
        @EpochSecondsClock clock: () -> Long,
    ): ApiHolder = ApiHolder(sessionStore, scope, clock)

    @Provides
    @Singleton
    fun provideApiFactory(holder: ApiHolder): ApiFactory = holder.apiFactory

    @Provides
    fun provideRefreshTokens(holder: ApiHolder): RefreshTokens = holder.refreshTokens

    @Provides
    fun providePasswordChanger(repository: PasswordRepository): PasswordChanger = repository

    @Provides
    fun provideMyTripsSource(repository: MyTripsRepository): MyTripsSource = repository

    @Provides
    fun provideKeptTripEnds(trips: TripRepository): KeptTripEnds = KeptTripEnds(trips::sendUnconfirmedEnds)

    /**
     * A lazy accessor for repositories (`VehicleRepository`, `TripRepository`) that must not
     * eagerly resolve [TrackerApi] at Hilt-graph-construction time — [ApiHolder.api] can throw
     * if the server URL is genuinely absent, and eager resolution would let that exception
     * escape uncaught during ViewModel construction. Deferring the call to inside the
     * repository's own suspend function lets its existing try/catch convert it into
     * `Result.failure`.
     */
    @Provides
    fun provideTrackerApiProvider(holder: ApiHolder): TrackerApiProvider = TrackerApiProvider(holder::api)

    @Provides
    fun provideBoundApiProvider(holder: ApiHolder): BoundApiProvider = object : BoundApiProvider {
        override fun get(): BoundApi? = holder.boundApi()
        override fun forAccount(expectedAccount: String): BoundApi? = holder.boundApiForAccount(expectedAccount)
    }

    /** The agency's map files: in `noBackupFilesDir`, because tens of megabytes would push the app past its backup limit. */
    @Provides
    @Singleton
    fun provideMapFileStore(@ApplicationContext context: Context): MapFileStore =
        MapFileStore(File(context.noBackupFilesDir, "map"))

    @Provides
    @Singleton
    fun provideMapFileFetcher(): MapFileFetcher = MapFileDownloader(MapFileDownloader.client())

    @Provides
    fun provideMapServer(holder: ApiHolder): MapServer = TrackerMapServer(holder::boundApi)

    @Provides
    fun providePrivacyPolicySource(holder: ApiHolder): PrivacyPolicySource = TrackerPrivacyPolicy(holder::boundApi)

    @Provides
    fun provideMapFileSource(repository: MapRepository): MapFileSource = repository

    @Provides
    fun provideOfflineMapSource(repository: MapRepository): OfflineMapSource = repository

    @Provides
    @EpochSecondsClock
    fun provideClock(): () -> Long = { System.currentTimeMillis() / 1000 }

    @Provides
    @ElapsedMillisClock
    fun provideElapsedClock(): () -> Long = SystemClock::elapsedRealtime

    @Provides
    fun provideZoneId(): ZoneId = ZoneId.systemDefault()

    /**
     * How long launch lets a tracking service the system is restarting mark itself active before
     * a stored trip is taken as interrupted. Without it, a healthy shift would get the resume
     * prompt whenever the app opened a moment ahead of the service. Only a trip with no service
     * waits it out.
     */
    @Provides
    @ServiceAnnounceGrace
    fun provideServiceAnnounceGrace(): Duration = Duration.ofSeconds(2)

    @Provides
    @Singleton
    fun provideServiceController(@ApplicationContext context: Context): ServiceController =
        ServiceControllerImpl(
            context,
            cancelTripNotifications = { TrackingNotification(context).cancel() },
            postResume = { TrackingNotification(context).postResumeIfPermitted() },
        )

    @Provides
    fun provideThemeController(@ApplicationContext context: Context): ThemeController = themeController(context)

    @Provides
    fun provideRestartTracking(
        @ApplicationContext context: Context,
        tripStateStore: TripStateStore,
        serviceController: ServiceController,
        @EpochSecondsClock clock: () -> Long,
    ): RestartTracking = RestartTracking(
        tripStateStore = tripStateStore,
        serviceController = serviceController,
        resumeNotifier = ResumeNotifier { TrackingNotification(context).postResumeIfPermitted() },
        clock = clock,
        canReportInBackground = { context.canReportInBackground() },
        appInFront = ::appInFront,
    )
}
