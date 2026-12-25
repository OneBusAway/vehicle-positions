package org.onebusaway.vehicletracker.data

import android.content.Context
import android.util.Log
import androidx.datastore.core.DataStore
import androidx.datastore.preferences.core.MutablePreferences
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.emptyPreferences
import androidx.datastore.preferences.core.longPreferencesKey
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.core.CorruptionException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.catch
import kotlinx.coroutines.flow.emitAll
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.flowOn
import kotlinx.coroutines.flow.map
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.onebusaway.vehicletracker.data.api.LoginResponse
import java.io.IOException
import java.security.GeneralSecurityException
import java.util.Base64

/**
 * The driver's session. [refreshToken] and [accessExpiresAtEpochSec] are null for a session saved
 * by a build that did not keep them.
 *
 * [email] is the one the driver last signed in with. It stays when the tokens are cleared, so
 * signing in again after a session ends asks only for the password, and goes when the driver signs
 * out, for the next driver; null before the first sign-in, after a sign-out, or when an older build
 * stored the session.
 */
data class Session(
    val serverUrl: String?,
    val token: String?,
    val issuedAtEpochSec: Long?,
    val refreshToken: String? = null,
    val accessExpiresAtEpochSec: Long? = null,
    val email: String? = null,
) {
    /**
     * Whether requests can go out without the driver signing in again: there is an access token,
     * and either a refresh token to renew it with or time left on it. A refresh token the server
     * will refuse still counts until a request finds that out and drops it.
     */
    fun isSignedIn(nowEpochSec: Long): Boolean {
        if (token == null) return false
        if (refreshToken != null) return true
        val expiresAt = accessExpiresAtEpochSec
            ?: issuedAtEpochSec?.plus(OLD_BUILD_TOKEN_LIFETIME_SEC)
            ?: return false
        return nowEpochSec < expiresAt
    }

    /**
     * When to refresh the access token before it expires, so requests don't meet a 401: a minute
     * early, or halfway through a lifetime shorter than two minutes. Null when there is no refresh
     * token, or no expiry to count from.
     */
    val refreshDueAtEpochSec: Long?
        get() {
            if (refreshToken == null) return null
            val expiresAt = accessExpiresAtEpochSec ?: return null
            val issuedAt = issuedAtEpochSec ?: return null
            return expiresAt - minOf(MAX_EARLY_REFRESH_SEC, (expiresAt - issuedAt) / 2)
        }

    /** The signed-in driver's user id on the server, or null when there is no readable token. */
    val driverId: String? get() = token?.let(::jwtSubject)

    /** Whether the account signed in is a viewer's, by [isViewerToken]. */
    val isViewer: Boolean get() = token?.let(::isViewerToken) ?: false
}

/**
 * How long the builds before refresh took a token to last. A session they saved has no expiry and
 * no refresh token, so it is held to the same 24 hours from sign-in.
 */
private const val OLD_BUILD_TOKEN_LIFETIME_SEC = 24 * 3600L

private const val MAX_EARLY_REFRESH_SEC = 60L

/**
 * The `sub` claim of the server's JWT, which is the user id `/trips/end` checks a trip against.
 * Read without checking the signature: the token came from the server, and this only decides
 * which driver a trip stored on this phone belongs to.
 */
internal fun jwtSubject(token: String): String? = jwtClaim(token, "sub")

/**
 * Whether [token] is a viewer's: an account the server lets look at its admin site and refuses
 * every driver call. Read from the `role` claim without checking the signature, as [jwtSubject]
 * is: this only decides what the phone tells the person holding it.
 */
internal fun isViewerToken(token: String): Boolean = jwtClaim(token, "role") == VIEWER_ROLE

/** The server's name for the admin site's read-only role. */
private const val VIEWER_ROLE = "viewer"

private fun jwtClaim(token: String, name: String): String? = try {
    token.split('.').getOrNull(1)?.let { payload ->
        val claims = Json.parseToJsonElement(String(Base64.getUrlDecoder().decode(payload), Charsets.UTF_8))
        claims.jsonObject[name]?.jsonPrimitive?.contentOrNull
    }
} catch (e: IllegalArgumentException) {
    // Not Base64url, not JSON, or not a JSON object: no claim to read.
    null
}

/** What a sign-in or a refresh hands out, with its times on the phone's clock. */
data class IssuedTokens(
    val accessToken: String,
    val refreshToken: String,
    val accessExpiresAtEpochSec: Long,
    val issuedAtEpochSec: Long,
)

/**
 * The tokens in this reply, timed from [nowEpochSec], the moment it arrived. `expires_in` is
 * relative, so a phone clock that disagrees with the server's does not move the expiry.
 */
fun LoginResponse.issuedAt(nowEpochSec: Long) = IssuedTokens(
    accessToken = accessToken,
    refreshToken = refreshToken,
    accessExpiresAtEpochSec = nowEpochSec + expiresIn,
    issuedAtEpochSec = nowEpochSec,
)

interface SessionStore {
    val session: Flow<Session>
    suspend fun saveLogin(serverUrl: String, email: String, tokens: IssuedTokens)

    /**
     * Saves the pair a refresh handed out for [spentRefreshToken], keeping the server URL and the
     * email. It saves nothing unless [spentRefreshToken] is still the stored refresh token: a
     * sign-out or a sign-in while the refresh was out has replaced the session that spent it, and
     * saving would bring that session back.
     */
    suspend fun saveRefreshed(tokens: IssuedTokens, spentRefreshToken: String)

    /**
     * Forgets the refresh token [spent] and keeps the access token, which works until it expires. It removes nothing
     * when another refresh token is stored: a sign-in or a refresh saved it after [spent] was read, and it is theirs.
     */
    suspend fun dropRefreshToken(spent: String)
    suspend fun clearToken()

    /** Readies the phone for the next driver: the tokens and the email go, and the server stays. */
    suspend fun clearTokenAndEmail()
}

/** Internal, not private, only because [org.onebusaway.vehicletracker.di.AppModule] provides the store. */
internal val Context.sessionDataStore: DataStore<Preferences> by appPreferences("session")

private const val LOG_TAG = "SessionStore"

/**
 * Persists the driver's session, with both tokens encrypted by [cryptor] before they reach disk.
 *
 * Takes a `DataStore<Preferences>` rather than a `Context` — the same trade
 * [DataStoreTripStateStore] makes — so the upgrade path from the previous build can be
 * unit-tested without an emulator.
 *
 * Only the tokens are encrypted. The server URL, the email and the two timestamps are not
 * credentials, and leaving them in the clear keeps the upgrade to a single key.
 */
class EncryptedSessionStore(
    private val dataStore: DataStore<Preferences>,
    private val cryptor: Cryptor,
) : SessionStore {
    private object Keys {
        val SERVER_URL = stringPreferencesKey("server_url")
        val EMAIL = stringPreferencesKey("email")
        val TOKEN = stringPreferencesKey("token_enc")
        val TOKEN_ISSUED_AT = longPreferencesKey("token_issued_at")
        val TOKEN_EXPIRES_AT = longPreferencesKey("token_expires_at")
        val REFRESH_TOKEN = stringPreferencesKey("refresh_token_enc")

        /**
         * The plaintext token written by builds before this one, read once so an upgrade does not
         * sign out every logged-in driver, then removed.
         *
         * TODO: drop this key and [migrateLegacyToken] one release after the encrypted store ships.
         */
        val LEGACY_TOKEN = stringPreferencesKey("token")
    }

    // Each read decrypts both tokens, a Keystore call that takes up to 20 ms on a phone, and the view models read
    // the session on the main thread, so the reads run on the IO dispatcher.
    override val session: Flow<Session> = flow {
        migrateLegacyToken()
        emitAll(
            dataStore.data
                // Transient, non-corruption I/O failures retry so later sign-ins still reach
                // ApiHolder and AppNavViewModel (#1258). Production sessionDataStore replaces
                // corrupt files via its configured corruption handler. If corruption reaches this
                // fallback, it emits emptyPreferences() and completes the flow; it does not
                // resubscribe. This fallback is retained for stores that still surface corruption,
                // including test fakes.
                .catch { e ->
                    if (e is CorruptionException) emit(emptyPreferences()) else throw e
                }
                .retryWithEmptyOnIoFailure(LOG_TAG, "the session")
                .map { prefs ->
                    Session(
                        serverUrl = prefs[Keys.SERVER_URL],
                        token = readToken(prefs),
                        issuedAtEpochSec = prefs[Keys.TOKEN_ISSUED_AT],
                        refreshToken = readRefreshToken(prefs),
                        accessExpiresAtEpochSec = prefs[Keys.TOKEN_EXPIRES_AT],
                        email = prefs[Keys.EMAIL],
                    )
                },
        )
    }.flowOn(Dispatchers.IO)

    /**
     * Re-encrypts a token left by a build that stored it in the clear.
     *
     * The whole upgrade is one DataStore transaction: the ciphertext lands and the plaintext key
     * is dropped together, or neither happens. So an interruption — or a Keystore that cannot
     * encrypt right now — leaves the legacy token exactly where it was, [readToken] keeps serving
     * it, and the next launch retries. A failed migration never signs the driver out.
     */
    private suspend fun migrateLegacyToken() {
        try {
            if (!dataStore.data.first().contains(Keys.LEGACY_TOKEN)) return
            dataStore.edit { prefs ->
                val legacy = prefs[Keys.LEGACY_TOKEN] ?: return@edit
                // An already-encrypted token wins: it is at least as new as the plaintext one, so
                // re-encrypting would roll the session back.
                if (!prefs.contains(Keys.TOKEN)) {
                    prefs[Keys.TOKEN] = cryptor.encrypt(legacy)
                }
                prefs.remove(Keys.LEGACY_TOKEN)
            }
        } catch (e: GeneralSecurityException) {
            AppLog.w(LOG_TAG, "Could not encrypt the stored token; leaving it for the next launch.", e)
        } catch (e: IOException) {
            AppLog.w(LOG_TAG, "Could not read session storage to encrypt the stored token.", e)
        }
    }

    /**
     * A token that cannot be decrypted — the Keystore key is gone after a restore to a new device,
     * or was replaced because it had become unreadable — is reported as no token. The flow emits
     * `token = null` and the existing launch-destination check sends the driver to login.
     *
     * This store does not delete the stored value, but that is not a promise the token is
     * recoverable: [KeystoreCryptor] regenerates the key when it cannot read the old one, so by
     * the time a decrypt fails here the ciphertext is usually already unrecoverable. It is
     * overwritten at the next login.
     */
    private fun readToken(prefs: Preferences): String? {
        val stored = prefs[Keys.TOKEN] ?: return prefs[Keys.LEGACY_TOKEN]
        return try {
            cryptor.decrypt(stored)
        } catch (e: GeneralSecurityException) {
            AppLog.w(LOG_TAG, "Stored token could not be decrypted; treating the driver as logged out.", e)
            null
        }
    }

    /**
     * Read like [readToken]: a refresh token that cannot be decrypted is reported as none. The
     * access token is read on its own, so the driver stays signed in until it expires.
     */
    private fun readRefreshToken(prefs: Preferences): String? {
        val stored = prefs[Keys.REFRESH_TOKEN] ?: return null
        return try {
            cryptor.decrypt(stored)
        } catch (e: GeneralSecurityException) {
            AppLog.w(LOG_TAG, "Stored refresh token could not be decrypted; treating it as absent.", e)
            null
        }
    }

    override suspend fun saveLogin(serverUrl: String, email: String, tokens: IssuedTokens) =
        save(serverUrl, email, tokens, spentRefreshToken = null)

    override suspend fun saveRefreshed(tokens: IssuedTokens, spentRefreshToken: String) =
        save(serverUrl = null, email = null, tokens, spentRefreshToken)

    /**
     * Saves [tokens], and [serverUrl] and [email] unless they are null. A refresh, which passes
     * the [spentRefreshToken], saves nothing unless the session that spent it is still stored.
     */
    private suspend fun save(serverUrl: String?, email: String?, tokens: IssuedTokens, spentRefreshToken: String?) {
        // Encrypt before opening the transaction, so a Keystore failure reaches the caller without
        // half-writing a session: AuthRepository.login turns it into Result.failure, and
        // TokenRefresher drops the refresh token the server has just spent.
        val access = cryptor.encrypt(tokens.accessToken)
        val refresh = cryptor.encrypt(tokens.refreshToken)
        dataStore.edit { prefs ->
            // A refresh renews the session that spent the refresh token. With no access token
            // stored, a sign-out or a 401 cleared that session while the refresh was out; with
            // another refresh token stored, a sign-in replaced it. Writing the refresh would sign
            // the old driver back in. Checked inside the transaction, so a sign-in can't land
            // between the check and the write.
            if (spentRefreshToken != null &&
                (!prefs.contains(Keys.TOKEN) || readRefreshToken(prefs) != spentRefreshToken)
            ) {
                Log.i(LOG_TAG, "The session changed while a refresh was out; dropping the refreshed tokens.")
                return@edit
            }
            if (serverUrl != null) prefs[Keys.SERVER_URL] = serverUrl
            if (email != null) prefs[Keys.EMAIL] = email
            prefs[Keys.TOKEN] = access
            prefs[Keys.REFRESH_TOKEN] = refresh
            prefs[Keys.TOKEN_ISSUED_AT] = tokens.issuedAtEpochSec
            prefs[Keys.TOKEN_EXPIRES_AT] = tokens.accessExpiresAtEpochSec
            prefs.remove(Keys.LEGACY_TOKEN)
        }
    }

    override suspend fun dropRefreshToken(spent: String) {
        // Checked inside the transaction, as in save, so a sign-in can't land between the check and the removal.
        dataStore.edit { prefs -> if (readRefreshToken(prefs) == spent) prefs.remove(Keys.REFRESH_TOKEN) }
    }

    override suspend fun clearToken() {
        dataStore.edit { prefs -> removeTokens(prefs) }
    }

    override suspend fun clearTokenAndEmail() {
        dataStore.edit { prefs ->
            removeTokens(prefs)
            prefs.remove(Keys.EMAIL)
        }
    }

    private fun removeTokens(prefs: MutablePreferences) {
        prefs.remove(Keys.TOKEN)
        prefs.remove(Keys.TOKEN_ISSUED_AT)
        prefs.remove(Keys.REFRESH_TOKEN)
        prefs.remove(Keys.TOKEN_EXPIRES_AT)
        prefs.remove(Keys.LEGACY_TOKEN)
    }
}
