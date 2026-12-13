package org.onebusaway.vehicletracker.data.api

import kotlinx.serialization.json.Json
import okhttp3.Interceptor
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import retrofit2.Retrofit
import retrofit2.converter.kotlinx.serialization.asConverterFactory
import java.io.IOException
import java.util.concurrent.TimeUnit

/** The paths that hand out tokens. They go without one: see [TokenAuthenticator]. */
private val TOKEN_EXCHANGE_PATHS = listOf("/api/v1/auth/login", "/api/v1/auth/refresh")

private fun Request.isTokenExchange() = TOKEN_EXCHANGE_PATHS.any { url.encodedPath.endsWith(it) }

/**
 * Adds the access token to each request, refreshing it first through [refresher] when it is about
 * to expire.
 */
class AuthInterceptor(
    private val refresher: TokenRefresher? = null,
    private val tokenProvider: () -> String?,
    private val serverUrl: String? = null,
    private val expectedAccount: String? = null,
) : Interceptor {
    override fun intercept(chain: Interceptor.Chain): Response {
        val request = chain.request()
        if (request.isTokenExchange()) return chain.proceed(request)
        val cached = tokenProvider()
        if (cached == null) {
            if (expectedAccount != null) {
                throw IOException("Session changed before request could be authorized")
            }
            return chain.proceed(request)
        }
        val token = refresher?.beforeExpiry(cached, serverUrl, expectedAccount) ?: cached
        return chain.proceed(request.newBuilder().header("Authorization", "Bearer $token").build())
    }
}

/**
 * Builds the app's [TrackerApi]. Given a [refresher], its client also keeps the access token
 * fresh: it refreshes a token about to expire before the request, and one that got a 401 after it,
 * sending the request again.
 */
class ApiFactory private constructor(
    private val refresher: TokenRefresher?,
    private val tokenProviderForServerAndAccount: (String, String?) -> () -> String?,
) {
    constructor(
        refresher: TokenRefresher? = null,
        tokenProvider: () -> String?,
    ) : this(refresher, { _, _ -> tokenProvider })

    private val json = Json { ignoreUnknownKeys = true; explicitNulls = false }

    // The refresh call goes through this client as it is, with no access token and no
    // authenticator, so a refresh can never set off another. The API client shares its
    // connections. Neither follows a redirect, as on iOS: a 307 or 308 keeps the body, so the
    // password, the refresh token or a position would go to whatever host it names.
    private val baseClient = OkHttpClient.Builder()
        .connectTimeout(10, TimeUnit.SECONDS)
        .readTimeout(10, TimeUnit.SECONDS)
        .followRedirects(false)
        .build()

    fun create(baseUrl: String): TrackerApi = retrofit(baseUrl, clientFor(baseUrl, null)).create(TrackerApi::class.java)

    /** Builds a [TrackerApi] whose token lookup, early refresh, and 401 retry reject sessions outside [expectedAccount]. */
    fun createForAccount(baseUrl: String, expectedAccount: String): TrackerApi =
        retrofit(baseUrl, clientFor(baseUrl, expectedAccount)).create(TrackerApi::class.java)

    fun createRefreshApi(baseUrl: String): RefreshApi = retrofit(baseUrl, baseClient).create(RefreshApi::class.java)

    private fun clientFor(baseUrl: String, expectedAccount: String?): OkHttpClient = baseClient.newBuilder()
        .addInterceptor(AuthInterceptor(refresher, tokenProviderForServerAndAccount(baseUrl, expectedAccount), baseUrl, expectedAccount))
        .apply { if (refresher != null) authenticator(TokenAuthenticator(refresher, baseUrl, expectedAccount)) }
        .build()

    private fun retrofit(baseUrl: String, client: OkHttpClient): Retrofit {
        val normalized = if (baseUrl.endsWith("/")) baseUrl else "$baseUrl/"
        return Retrofit.Builder()
            .baseUrl(normalized)
            .client(client)
            .addConverterFactory(json.asConverterFactory("application/json".toMediaType()))
            .build()
    }

    companion object {
        /** Builds an [ApiFactory] whose bearer-token lookup is bound to the target [serverUrl]. */
        fun forServers(
            refresher: TokenRefresher? = null,
            tokenProvider: (serverUrl: String) -> String?,
        ): ApiFactory = ApiFactory(refresher) { url, _ -> { tokenProvider(url) } }

        /**
         * Builds an [ApiFactory] whose bearer-token lookup is bound to [serverUrl] and, when
         * non-null, [expectedAccount].
         */
        fun forServerAccounts(
            refresher: TokenRefresher? = null,
            tokenProvider: (serverUrl: String, expectedAccount: String?) -> String?,
        ): ApiFactory = ApiFactory(refresher) { url, account -> { tokenProvider(url, account) } }
    }
}
