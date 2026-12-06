import Foundation
import Testing
@testable import VehicleTracker

/// What a refresh that failed tells the refresher, with the reason it logs.
@Suite struct RefreshReplyTests {
    @Test func onlyA401RefusesTheToken() {
        #expect(TrackerClient.refreshReply(after: APIError.status(401, message: "invalid refresh token")) == .refused)
        #expect(TrackerClient.refreshReply(after: APIError.status(503, message: "")) == .unreachable("refresh failed with HTTP 503"))
        #expect(TrackerClient.refreshReply(after: APIError.transport("The Internet connection appears to be offline."))
                == .unreachable("The Internet connection appears to be offline."))
    }

    /// A 200 that is not a token pair, such as a captive portal's page.
    @Test func aReplyThatIsNotATokenPairSaysSo() {
        #expect(TrackerClient.refreshReply(after: APIError.decoding("keyNotFound(accessToken)"))
                == .unreachable("the server's reply could not be read"))
    }

    /// Only a reply that could not be read is logged as one: anything else is
    /// logged as what it is.
    @Test func anyOtherFailureIsLoggedAsWhatItIs() {
        #expect(TrackerClient.refreshReply(after: CancellationError()) == .unreachable("CancellationError()"))
    }
}
