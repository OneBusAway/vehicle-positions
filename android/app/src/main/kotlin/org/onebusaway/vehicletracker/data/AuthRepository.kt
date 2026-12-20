package org.onebusaway.vehicletracker.data

import android.util.Log
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.first
import kotlinx.serialization.SerializationException
import org.onebusaway.vehicletracker.data.api.ApiFactory
import org.onebusaway.vehicletracker.data.api.LoginRequest
import org.onebusaway.vehicletracker.data.api.TrackerApiProvider
import org.onebusaway.vehicletracker.di.EpochSecondsClock
import org.onebusaway.vehicletracker.service.BacklogUploadScheduler
import org.onebusaway.vehicletracker.service.scheduleIfQueued
import retrofit2.HttpException
import java.io.IOException
import java.net.UnknownServiceException
import javax.inject.Inject

private const val TAG = "AuthRepository"

class AuthRepository @Inject constructor(
    private val sessionStore: SessionStore,
    private val tripStateStore: TripStateStore,
    private val apiFactory: ApiFactory,
    private val apiProvider: TrackerApiProvider,
    private val offlineQueue: OfflineFixQueue,
    private val backlogScheduler: BacklogUploadScheduler,
    @param:EpochSecondsClock private val clock: () -> Long,
) {
    /**
     * Signs in, unless the account is a viewer's: the server signs one in for its admin site, but refuses it every driver
     * call. Then nothing is saved and nothing on the phone changes, and the sign-in fails with [ApiError.ViewerAccount].
     */
    suspend fun login(serverUrl: String, email: String, password: String): Result<Unit> = try {
        val resp = apiFactory.create(serverUrl).login(LoginRequest(email, password))
        if (isViewerToken(resp.accessToken)) {
            Result.failure(ApiError.ViewerAccount)
        } else {
            dropTripFromAnotherServer(serverUrl)
            dropOccupancyForAnotherDriver(jwtSubject(resp.accessToken))
            val previousOwner = offlineQueue.owner()
            offlineQueue.claimFor(offlineQueueAccount(serverUrl, email))
            try {
                sessionStore.saveLogin(serverUrl, email, resp.issuedAt(clock()))
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                handQueueBackTo(previousOwner)
                throw e
            }
            // The fixes left in the queue now are this driver's. A backlog job that ran while nobody was signed in to
            // them gave up and won't run again until another fix is queued, which may be the next trip's. One that the
            // server refused while the session was over may be hours into its wait, and none can be getting through:
            // until now no session was good.
            backlogScheduler.scheduleIfQueued(offlineQueue, afresh = true)
            Result.success(Unit)
        }
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        Result.failure(mapLoginError(e, serverUrl))
    }

    /**
     * For a sign-in that could not be saved. A driver signed in before it still is, and a trip they have running may queue
     * more fixes: in a queue left with the driver who tried, those would go up as theirs at their next sign-in.
     */
    private suspend fun handQueueBackTo(previousOwner: String?) {
        try {
            previousOwner?.let { offlineQueue.claimFor(it) }
        } catch (e: IOException) {
            AppLog.w(TAG, "Could not hand the queued fixes back after a sign-in that was not saved", e)
        }
    }

    /**
     * A trip stored for another server stays open there, and would otherwise be picked up here: Resume would send its
     * reports to [serverUrl]. Dropped once the sign-in has worked, and before it is saved, so the new token never sits
     * next to it. The old server's admin can end it there. Not kept as an end to send, which would go here too.
     */
    private suspend fun dropTripFromAnotherServer(serverUrl: String) {
        val trip = storedTrip() ?: return
        val tripServer = trip.server(sessionStore.session.first().serverUrl) ?: return
        if (sameServer(tripServer, serverUrl)) return
        Log.i(TAG, "Dropped trip ${trip.tripDbId}: it is open on another server than the one signed in to")
        tripStateStore.clearActiveTrip()
    }

    /**
     * Sign in again takes any driver's email, and goes back to the open trip. How full the vehicle is was said by
     * whoever had it before, so it stays only for the driver who started the trip, as its end does, and not when
     * either is unknown: a trip with none sends none, where a stale one would tell riders the wrong thing.
     */
    private suspend fun dropOccupancyForAnotherDriver(driverId: String?) {
        val trip = storedTrip() ?: return
        if (trip.occupancy == null || (driverId != null && driverId == trip.driverId)) return
        tripStateStore.setOccupancy(trip.tripDbId, null)
    }

    /**
     * The stored trip, for the two tidy-ups above. Not off [TripStateStore.activeTrip], which answers a read that
     * failed as no trip, so one failed read skipped both. When the file still can't be read after the retries the
     * sign-in goes on without them, as it did: a sign-in the server took is not undone for a file on the phone.
     */
    private suspend fun storedTrip(): ActiveTrip? = try {
        tripStateStore.readActiveTripPatiently()
    } catch (e: IOException) {
        AppLog.w(TAG, "Could not read the stored trip at sign-in; left as it is", e)
        null
    }

    /** Tells the server this session is over. The caller signs out on this phone whatever comes back. */
    suspend fun logout(): Result<Unit> = try {
        apiProvider.get().logout()
        Result.success(Unit)
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        Result.failure(mapHttpError(e))
    }

    /**
     * Ends the session on this phone only, for one the server has already ended: there is nothing left to log out of.
     * The server and the email stay, so signing in again asks only for the password. A write that fails is logged: the
     * driver still goes to Sign in, and the next 401 ends the session again.
     */
    suspend fun endSessionLocally() = recordLocally("the end of the session") { sessionStore.clearToken() }

    /** For the next driver: the email goes too, and the server stays. A write that fails is logged, as in [endSessionLocally]. */
    suspend fun forgetDriver() = recordLocally("the sign-out") { sessionStore.clearTokenAndEmail() }
}

private const val HTTP_NOT_FOUND = 404
private const val HTTP_METHOD_NOT_ALLOWED = 405
private const val HTTP_TOO_MANY_REQUESTS = 429

/**
 * A sign-in reads a status its own way, because a 404 or a 429 means something different here
 * than on any other call. A success that isn't our JSON reads the same as a 404. A cleartext
 * refusal has to be caught before [mapHttpError], which takes it for no network. It asks for an
 * https address only when [serverUrl], the address typed, is http. On an https address it can
 * only mean the phone offers none of the TLS versions or ciphers the client allows, which typing
 * http wouldn't fix: OkHttp finds that before any handshake, so the server plays no part.
 */
internal fun mapLoginError(e: Exception, serverUrl: String): ApiError = when {
    e is HttpException && (e.code() == HTTP_NOT_FOUND || e.code() == HTTP_METHOD_NOT_ALLOWED) ->
        ApiError.NotATrackerServer
    e is HttpException && e.code() == HTTP_TOO_MANY_REQUESTS -> ApiError.TooManyAttempts
    e is SerializationException -> ApiError.NotATrackerServer
    e is UnknownServiceException && serverUrl.startsWith("http://") -> ApiError.CleartextBlocked
    e is UnknownServiceException -> ApiError.Other("service refused for an https address")
    else -> mapHttpError(e)
}
