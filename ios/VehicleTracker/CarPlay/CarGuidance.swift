/// When the car starts turn-by-turn guidance for a trip. Each start goes
/// through `starts`, so the car has one rule for it.
nonisolated enum CarGuidance {
    /// Whether the car starts guidance for the trip in `phase`, with
    /// `navigatingTripID` the trip guidance runs for now, if any, and
    /// `suspendedTripID` the trip whose guidance was given up to the car's own
    /// navigation. A different run is a fresh start, even while guidance runs
    /// for the one before it.
    ///
    /// Only a running trip starts it. A trip being ended never does: ended
    /// from a paused trip, whose screen has no guidance, a session started for
    /// the length of the request would put up the first stop, and could take
    /// over another app's guidance, only to finish again.
    static func starts(phase: TripSession.Phase, navigatingTripID: String?, suspendedTripID: String?) -> Bool {
        switch phase {
        case .active(let active):
            active.trip.id != suspendedTripID && active.trip.id != navigatingTripID
        case .signedOut, .idle, .starting, .paused, .ending:
            false
        }
    }
}
