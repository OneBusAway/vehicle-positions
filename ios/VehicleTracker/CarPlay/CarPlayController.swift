import CarPlay
import CoreLocation
import Observation
import OSLog
import UIKit

/// Everything the car screen shows, driven by `TripSession` (spec §6). One
/// per CarPlay connection; it owns the map template, the map view controller
/// in the CarPlay window, and whatever navigation session is running.
@MainActor
final class CarPlayController: NSObject, CPMapTemplateDelegate {
    let session: TripSession
    let interface: CPInterfaceController
    let window: CPWindow
    let map = RouteMapViewController()
    let mapTemplate = CPMapTemplate()

    private var navigation: CPNavigationSession?
    private var navigationTripID: String?
    private var trip: CPTrip?
    /// One reusable maneuver per stop sequence. CarPlay tracks maneuvers by
    /// identity, so a new deviation edits the card the driver is reading
    /// instead of replacing it.
    private var maneuversByStop: [Int: CPManeuver] = [:]
    /// The stop sequences currently in `upcomingManeuvers`, and every sequence
    /// already handed to the session: maneuvers may only be added once, in
    /// chronological order.
    private var upcomingSequences: [Int] = []
    private var addedSequences: Set<Int> = []
    /// The banner we presented and the title it is showing: the alert so a
    /// dismissal of somebody else's banner is not mistaken for the driver
    /// dismissing ours, the title so a standing banner is only rewritten
    /// when the distance on it has actually changed. Nil means none of ours
    /// is up.
    private var offRouteBanner: (alert: CPNavigationAlert, title: String)?
    /// Whether this off-route stretch has already had its banner. The driver
    /// dismissing one must not bring it straight back on the next fix: the
    /// vehicle has to be back on route before another may be presented.
    private var offRouteEpisodeSeen = false
    private var details: CPInformationTemplate?
    private var isPanning = false
    private var lastPanTranslation = CGPoint.zero
    /// Set for the span of a `load` call, so a second tap on a picker row —
    /// or on the alert's Start button, or an earlier list still on screen
    /// behind it — cannot push a second list or fire a second start while
    /// the first is in flight.
    private var loading = false
    /// Cleared when the car goes away. Anything resumed after an `await` has
    /// to check it: pushing a template onto a dead interface controller is at
    /// best wasted work, and the templates would outlive the scene.
    private var connected = true
    /// The trip the car's built-in navigation cancelled our session for, or
    /// nil when guidance is ours to run. Guidance stays off until the driver
    /// asks for it back, or the trip changes: a different trip starts fresh.
    private var guidanceSuspendedForTripID: String?

    /// The car screen's controls are rebuilt only when what they say changes;
    /// reassigning them on every fix makes CarPlay redraw the bar.
    private var lastActiveChrome: (isPanning: Bool, ending: Bool, guidanceSuspended: Bool)?
    /// Tracks in-flight modal dismissals or root pops triggered by phase sync so
    /// repeated `render()` passes while animated transitions run do not fire twice.
    private var isDismissingModal = false
    private var isPoppingPickers = false
    private let log = Logger(subsystem: "org.onebusaway.vehicletracker", category: "carplay")

    private lazy var endBarButton = CPBarButton(title: CarPlayTemplates.end) { [weak self] _ in self?.confirmEnd() }
    private lazy var detailsBarButton = CPBarButton(title: String(localized: "Details", comment: "CarPlay: the navigation bar button during a trip that opens the trip's details: route, run, schedule, next stop, reports and GPS.")) { [weak self] _ in self?.showDetails() }
    /// Offered in place of Details while the car's own navigation has taken
    /// guidance away: tapping it hands the car screen back to us.
    private lazy var guidanceBarButton = CPBarButton(title: String(localized: "Guidance", comment: "CarPlay: the navigation bar button, once the car's own navigation has stopped this app's, that brings back the guidance to the trip's next stop.")) { [weak self] _ in
        guard let self else { return }
        guidanceSuspendedForTripID = nil
        render()
    }
    private lazy var donePanningBarButton = CPBarButton(title: String(localized: "Done", comment: "CarPlay: the navigation bar button that stops moving the map by hand.")) { [weak self] _ in
        self?.mapTemplate.dismissPanningInterface(animated: true)
    }
    private lazy var activeMapButtons = CarPlayTemplates.mapButtons(
        onPan: { [weak self] in self?.mapTemplate.showPanningInterface(animated: true) },
        onZoomIn: { [weak self] in self?.map.zoom(by: 2) },
        onZoomOut: { [weak self] in self?.map.zoom(by: 0.5) }
    )

    init(session: TripSession, interface: CPInterfaceController, window: CPWindow) {
        self.session = session
        self.interface = interface
        self.window = window
        super.init()
    }

    func start() {
        window.rootViewController = map
        mapTemplate.mapDelegate = self
        mapTemplate.automaticallyHidesNavigationBar = false
        interface.setRootTemplate(mapTemplate, animated: false, completion: nil)
        render()
        observe()
    }

    func stop() {
        // The car is going away, not the trip: the phone keeps reporting.
        connected = false
        tearDownGuidance(reason: .cancelled)
    }

    func contentStyleDidChange(_ style: UIUserInterfaceStyle) {
        map.overrideUserInterfaceStyle = style
        // The annotation images bake `UIColor.label` and `.systemBackground`
        // in when they are drawn, so they have to be drawn again.
        map.refreshGlyphs()
    }

    // MARK: Observation

    /// `withObservationTracking` fires once; re-arm after every change, on
    /// the main actor, where every render happens.
    private func observe() {
        withObservationTracking {
            _ = session.phase
            _ = session.latest
            _ = session.reporting
            // The details template shows the count; it must not depend on
            // `reporting` happening to be rewritten alongside it.
            _ = session.fixesSent
        } onChange: { [weak self] in
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.render()
                self.observe()
            }
        }
    }

    // MARK: Rendering

    func render() {
        switch session.phase {
        case .signedOut, .idle, .starting:
            renderIdle()
        case .paused(let active):
            renderPaused(active)
        case .active(let active), .ending(let active):
            renderActive(active)
        }
        syncPickerNavigation()
    }

    private var hasPushedPickers: Bool {
        interface.templates.contains { $0 !== mapTemplate && $0 !== details }
    }

    private func syncPickerNavigation() {
        let phase = session.phase
        let shouldPop = CarGuidance.popsPickers(phase: phase) && hasPushedPickers
        if let presented = interface.presentedTemplate,
           CarGuidance.dismissesModal(for: phase, askedTripID: presented.userInfo as? Int64) {
            guard !isDismissingModal else { return }
            isDismissingModal = true
            interface.dismissTemplate(animated: true) { [weak self] done, _ in
                guard let self else { return }
                self.isDismissingModal = false
                guard done, connected else { return }
                if CarGuidance.popsPickers(phase: self.session.phase) && self.hasPushedPickers {
                    self.popPickersToRoot()
                }
            }
        } else if shouldPop {
            popPickersToRoot()
        }
    }

    private func popPickersToRoot() {
        guard hasPushedPickers, !isPoppingPickers else { return }
        isPoppingPickers = true
        interface.popToRootTemplate(animated: true) { [weak self] _, _ in
            self?.isPoppingPickers = false
        }
    }

    private func renderIdle() {
        // Only `.idle` means the trip itself finished; `.signedOut` and
        // `.starting` are this session going away, not the run completing.
        tearDownGuidance(reason: session.phase == .idle ? .finished : .cancelled)
        dismissPanning()
        guidanceSuspendedForTripID = nil
        dismissDetails()
        map.setTrip(nil)
        map.update(nil, ring: .neutral)
        // Its setter re-arms user tracking, which fights the driver's own
        // panning; the setter itself ignores anything but a genuine change.
        map.showsPhoneLocation = true
        let buttons = CarPlayTemplates.idleBarButtons(phase: session.phase) { [weak self] in self?.startFlow() }
        mapTemplate.leadingNavigationBarButtons = buttons.leading
        mapTemplate.trailingNavigationBarButtons = buttons.trailing
        mapTemplate.mapButtons = []
    }

    private func renderPaused(_ active: ActiveTrip) {
        tearDownGuidance(reason: .cancelled)
        dismissPanning()
        guidanceSuspendedForTripID = nil
        dismissDetails()
        map.setTrip(active.trip)
        map.update(nil, ring: .neutral)
        let buttons = CarPlayTemplates.pausedBarButtons { [weak self] in self?.confirmEnd() }
        mapTemplate.leadingNavigationBarButtons = buttons.leading
        mapTemplate.trailingNavigationBarButtons = buttons.trailing
        mapTemplate.mapButtons = []
    }

    private func renderActive(_ active: ActiveTrip) {
        // One judgement for the marker's ring, the maneuver and the details,
        // the same one the phone shows.
        guard let status = TripStatus(phase: session.phase, latest: session.latest, reporting: session.reporting,
                                      reachedLastStop: session.reachedLastStop) else { return }
        map.setTrip(active.trip)
        map.update(session.latest, ring: status.ring)
        // A different run is a fresh start: whatever the car's navigation took
        // over for is over with the trip it was suspended on.
        let suspended = guidanceSuspendedForTripID == active.trip.id
        if !suspended {
            guidanceSuspendedForTripID = nil
        }
        if CarGuidance.starts(phase: session.phase, navigatingTripID: navigationTripID, suspendedTripID: guidanceSuspendedForTripID) {
            startGuidance(active)
        }
        updateGuidance(active, session.latest, answer: status.card.answer)
        updateOffRouteAlert(session.latest)

        let ending = session.phase.isEnding
        let chrome = (isPanning: isPanning, ending: ending, guidanceSuspended: suspended)
        if lastActiveChrome.map({ $0 == chrome }) != true {
            lastActiveChrome = chrome
            endBarButton.isEnabled = !ending
            mapTemplate.leadingNavigationBarButtons = [endBarButton]
            if isPanning {
                // The panning interface keeps up to two map buttons on screen;
                // none of ours make sense while the driver is dragging the map.
                mapTemplate.trailingNavigationBarButtons = [donePanningBarButton]
                mapTemplate.mapButtons = []
            } else {
                mapTemplate.trailingNavigationBarButtons = [suspended ? guidanceBarButton : detailsBarButton]
                mapTemplate.mapButtons = activeMapButtons
            }
        }

        if let details {
            if !interface.templates.contains(where: { $0 === details }) {
                // The driver popped it with the car's own back control.
                self.details = nil
            } else if interface.topTemplate === details {
                let items = detailItems(status)
                // Every fix rebuilds the same six strings; only a changed one
                // is worth making CarPlay redraw the template.
                if items.map(\.detail) != details.items.map(\.detail) {
                    details.items = items
                }
            }
        }
    }

    /// Why a navigation session is being torn down. CarPlay distinguishes a
    /// trip that finished from one that was called off, and so does the car's
    /// own navigation.
    private enum GuidanceEnd {
        /// The driver's run is over.
        case finished
        /// The run carries on without car-screen guidance: paused, the car
        /// disconnected, or the car's built-in navigation took over.
        case cancelled
    }

    private func tearDownGuidance(reason: GuidanceEnd) {
        switch reason {
        case .finished: navigation?.finishTrip()
        case .cancelled: navigation?.cancelTrip()
        }
        navigation = nil
        navigationTripID = nil
        trip = nil
        maneuversByStop = [:]
        upcomingSequences = []
        addedSequences = []
        lastActiveChrome = nil
        offRouteEpisodeSeen = false
        if offRouteBanner != nil {
            offRouteBanner = nil
            mapTemplate.dismissNavigationAlert(animated: false) { _ in }
        }
    }

    /// Takes the panning interface down before the chrome that carries its
    /// Done button is replaced, so the driver is never left dragging a map
    /// with no way out — and `isPanning` never leaks into the next trip.
    private func dismissPanning() {
        guard isPanning else { return }
        mapTemplate.dismissPanningInterface(animated: false)
        isPanning = false
        lastPanTranslation = .zero
    }

    private func dismissDetails() {
        if let details, interface.topTemplate === details {
            interface.popTemplate(animated: true, completion: nil)
        }
        details = nil
    }

    // MARK: Guidance

    /// One CPTrip from the first stop to the last, with the stops as the
    /// maneuvers CarPlay shows one at a time.
    private func startGuidance(_ active: ActiveTrip) {
        tearDownGuidance(reason: .cancelled)
        guard let first = active.trip.stops.first, let last = active.trip.stops.last else { return }
        let tz = TimeZone(identifier: active.trip.timezone)
        func waypoint(_ stop: TripStop) -> CPNavigationWaypoint {
            CPNavigationWaypoint(centerPoint: CPLocationCoordinate3D(latitude: stop.lat, longitude: stop.lon, altitude: CLLocationDistanceMax),
                                 locationThreshold: nil, name: stop.name, address: nil, entryPoints: [], timeZone: tz)
        }
        let choice = CPRouteChoice(summaryVariants: [active.trip.headsign], additionalInformationVariants: [active.trip.route.longName], selectionSummaryVariants: [active.trip.headsign])
        let trip = CPTrip(originWaypoint: waypoint(first), destinationWaypoint: waypoint(last), routeChoices: [choice])
        self.trip = trip
        navigation = mapTemplate.startNavigationSession(for: trip)
        navigationTripID = active.trip.id
    }

    /// `answer` is the status card's; it goes on the next stop's card once
    /// there is a fix to judge, never on the stop after it.
    private func updateGuidance(_ active: ActiveTrip, _ adherence: Adherence?, answer: String) {
        guard let navigation else { return }
        // A run frequencies.txt runs shows no stop times: they are the pattern's.
        let tz = active.trip.fromFrequencies ? nil : active.trip.timezone
        let stops = active.trip.stops
        let next = adherence?.nextStop ?? stops[0]

        func maneuver(for stop: TripStop, answer: String?) -> CPManeuver {
            let variants = CarPlayTemplates.maneuverVariants(stop: stop, answer: answer, timezone: tz)
            if let existing = maneuversByStop[stop.sequence] {
                if existing.instructionVariants != variants { existing.instructionVariants = variants }
                return existing
            }
            let made = CarPlayTemplates.maneuver(stop: stop, answer: answer, timezone: tz)
            maneuversByStop[stop.sequence] = made
            return made
        }

        // Never empty: the next stop is always one maneuver, with the stop
        // after it as the follower CarPlay may show alongside.
        var upcoming = [maneuver(for: next, answer: adherence == nil ? nil : answer)]
        var sequences = [next.sequence]
        if let index = stops.firstIndex(where: { $0.sequence == next.sequence }), index + 1 < stops.count {
            let following = stops[index + 1]
            upcoming.append(maneuver(for: following, answer: nil))
            sequences.append(following.sequence)
        }
        if sequences != upcomingSequences {
            upcomingSequences = sequences
            let fresh = zip(sequences, upcoming).filter { !addedSequences.contains($0.0) }.map(\.1)
            if !fresh.isEmpty {
                // A maneuver must be handed to the session, once and in
                // chronological order, before it may appear in `upcomingManeuvers`.
                navigation.add(fresh)
                addedSequences.formUnion(sequences)
            }
            navigation.upcomingManeuvers = upcoming
        }

        guard let adherence, let head = upcoming.first, let trip else { return }
        navigation.updateEstimates(CarPlayTemplates.stopEstimates(adherence: adherence), for: head)
        mapTemplate.update(CarPlayTemplates.tripEstimates(active: active, adherence: adherence), for: trip,
                           with: CarPlayTemplates.timeRemainingColor(for: adherence))
    }

    private func updateOffRouteAlert(_ adherence: Adherence?) {
        guard let adherence else { return }
        guard !adherence.isOnRoute else {
            if offRouteBanner != nil {
                offRouteBanner = nil
                mapTemplate.dismissNavigationAlert(animated: true) { _ in }
            }
            // Back on route: the next stretch off it earns a fresh banner.
            offRouteEpisodeSeen = false
            return
        }
        let title = CarPlayTemplates.offRouteTitle(adherence: adherence)
        if let banner = offRouteBanner {
            // Still off route: keep the distance on the standing banner honest
            // rather than presenting a second one.
            if let alert = mapTemplate.currentNavigationAlert, title != banner.title {
                offRouteBanner = (banner.alert, title)
                alert.updateTitleVariants(CarPlayTemplates.offRouteTitleVariants(title), subtitleVariants: [])
            }
            return
        }
        // The driver has already seen — and dismissed — this stretch's banner.
        guard !offRouteEpisodeSeen else { return }
        // Something else may own the banner; never stack ours on top of it.
        guard mapTemplate.currentNavigationAlert == nil else { return }
        let alert = CarPlayTemplates.offRouteAlert(adherence: adherence)
        offRouteBanner = (alert, title)
        offRouteEpisodeSeen = true
        mapTemplate.present(navigationAlert: alert, animated: true)
    }

    private func detailItems(_ status: TripStatus) -> [CPInformationItem] {
        CarPlayTemplates.detailItems(status: status, adherence: session.latest, fixesSent: session.fixesSent)
    }

    private func showDetails() {
        guard let status = TripStatus(phase: session.phase, latest: session.latest, reporting: session.reporting,
                                      reachedLastStop: session.reachedLastStop) else { return }
        if let details, interface.topTemplate === details { return }
        let template = CPInformationTemplate(title: CarPlayTemplates.trip, layout: .leading,
                                             items: detailItems(status), actions: [])
        details = template
        interface.pushTemplate(template, animated: true, completion: nil)
    }

    // MARK: CPMapTemplateDelegate

    func mapTemplateDidCancelNavigation(_ mapTemplate: CPMapTemplate) {
        // The *system* cancelled navigation: the car's built-in navigation
        // started, and only one of us may guide at a time. The driver's trip
        // and its reporting carry on — only the car-screen guidance stops,
        // and it stays stopped: starting a fresh session on the next fix
        // would fight the car for the screen, over and over. The trailing bar
        // button becomes "Guidance", so the driver can ask for it back.
        tearDownGuidance(reason: .cancelled)
        guidanceSuspendedForTripID = session.activeTrip?.trip.id
        render()
    }

    func mapTemplateDidShowPanningInterface(_ mapTemplate: CPMapTemplate) {
        isPanning = true
        lastPanTranslation = .zero
        map.followsVehicle = false
        render()
    }

    func mapTemplateDidDismissPanningInterface(_ mapTemplate: CPMapTemplate) {
        isPanning = false
        // Follow the vehicle again at whatever zoom the driver chose; the
        // follow distance is deliberately left alone.
        map.followsVehicle = true
        render()
    }

    func mapTemplate(_ mapTemplate: CPMapTemplate, panWith direction: CPMapTemplate.PanDirection) {
        var t = CGPoint.zero
        if direction.contains(.up) { t.y = 120 }
        if direction.contains(.down) { t.y = -120 }
        if direction.contains(.left) { t.x = 120 }
        if direction.contains(.right) { t.x = -120 }
        map.pan(by: t)
    }

    func mapTemplateDidBeginPanGesture(_ mapTemplate: CPMapTemplate) {
        lastPanTranslation = .zero
    }

    func mapTemplate(_ mapTemplate: CPMapTemplate, didUpdatePanGestureWithTranslation translation: CGPoint, velocity: CGPoint) {
        let delta = CGPoint(x: translation.x - lastPanTranslation.x, y: translation.y - lastPanTranslation.y)
        lastPanTranslation = translation
        map.pan(by: delta)
    }

    func mapTemplate(_ mapTemplate: CPMapTemplate, didDismiss navigationAlert: CPNavigationAlert, dismissalContext: CPNavigationAlert.DismissalContext) {
        // Only ours; another app's banner going away says nothing about the
        // driver. `offRouteEpisodeSeen` deliberately stays set: the banner is
        // gone, but it is not offered again until the vehicle has been back
        // on route and left it once more.
        guard navigationAlert === offRouteBanner?.alert else { return }
        offRouteBanner = nil
    }

    /// Runs `work`, then hands what it produced to `then` on the car screen.
    /// Every flow that fetches something wants the same guards around that:
    /// nothing may touch the interface controller once the car has gone,
    /// an expired sign-in pops to the root, and anything else presents the
    /// alert `failed` builds for it. Only one load runs at a time: a tap
    /// that lands while one is pending is dropped, so a slow fetch cannot be
    /// asked for twice and push its list twice.
    private func load<T: Sendable>(_ work: @escaping @MainActor () async throws -> T,
                                   then: @escaping @MainActor (T) -> Void,
                                   failed: @escaping @MainActor (any Error) -> CPAlertTemplate) {
        guard !loading else { return }
        loading = true
        Task { [weak self] in
            guard let self else { return }
            do {
                let value = try await work()
                // Cleared before `then`, which may start the next load itself.
                loading = false
                guard connected else { return }
                then(value)
            } catch {
                loading = false
                guard connected else { return }
                if CarGuidance.returnsToRoot(unauthorizedHandled: session.handleIfUnauthorized(error), error: error) {
                    popPickersToRoot()
                    return
                }
                interface.presentTemplate(failed(error), animated: true, completion: nil)
            }
        }
    }

    private func dismissAlert() {
        interface.dismissTemplate(animated: true, completion: nil)
    }

    private func dismissAlert(then work: @escaping () -> Void) {
        // Wait for the active alert to go before presenting another or acting
        // after it: CarPlay shows one modal at a time, and a failed dismissal
        // leaves the current alert in place.
        interface.dismissTemplate(animated: true) { [weak self] done, _ in
            guard let self, done, connected else { return }
            work()
        }
    }

    /// Vehicle → route → run, on list templates (spec §6.4), in the phone's
    /// words and order. Sign-in stays on the phone; everything after it
    /// happens here.
    private func startFlow() {
        load {
            try await self.session.loadVehicles()
        } then: { [weak self] _ in
            guard let self, case .idle = session.phase else { return }
            if session.vehicles.count == 1 {
                pickRoute(for: session.vehicles[0])
            } else {
                let sections = CarPlayTemplates.vehicleSections(session.vehicles, favorites: session.settings.favoriteVehicleIDs,
                                                                recents: session.settings.recentVehicleIDs) { [weak self] vehicle in
                    guard let self, !loading else { return }
                    pickRoute(for: vehicle)
                }
                interface.pushTemplate(CarPlayTemplates.list(title: PickerText.vehiclesTitle, sections: sections, maxItems: CPListTemplate.maximumItemCount, maxSections: CPListTemplate.maximumSectionCount), animated: true, completion: nil)
            }
        } failed: { [weak self] _ in
            CarPlayTemplates.errorAlert(PickerText.vehiclesLoadFailed) { self?.dismissAlert() }
        }
    }

    private func pickRoute(for vehicle: Vehicle) {
        load {
            try await self.session.routes()
        } then: { [weak self] routes in
            guard let self, case .idle = session.phase else { return }
            let sections = CarPlayTemplates.routeSections(routes, recentIDs: session.settings.recentRouteIDs) { [weak self] route in
                guard let self, !loading else { return }
                pickTrip(vehicle: vehicle, route: route)
            }
            interface.pushTemplate(CarPlayTemplates.list(title: PickerText.routesTitle, sections: sections, maxItems: CPListTemplate.maximumItemCount, maxSections: CPListTemplate.maximumSectionCount), animated: true, completion: nil)
        } failed: { [weak self] _ in
            CarPlayTemplates.errorAlert(PickerText.routesLoadFailed) { self?.dismissAlert() }
        }
    }

    private func pickTrip(vehicle: Vehicle, route: RouteInfo) {
        load {
            try await self.session.trips(routeID: route.id)
        } then: { [weak self] page in
            guard let self, case .idle = session.phase else { return }
            let items = CarPlayTemplates.tripItems(page, now: Date()) { [weak self] trip in
                guard let self, !loading else { return }
                confirmStart(vehicle: vehicle, route: route, trip: trip, timezone: page.timezone)
            }
            let list = CarPlayTemplates.list(title: PickerText.runsTitle, sections: [(nil, items)], maxItems: CPListTemplate.maximumItemCount, maxSections: CPListTemplate.maximumSectionCount)
            list.emptyViewTitleVariants = [PickerText.noRunsTitle(route: route)]
            interface.pushTemplate(list, animated: true, completion: nil)
        } failed: { [weak self] _ in
            CarPlayTemplates.errorAlert(PickerText.runsLoadFailed) { self?.dismissAlert() }
        }
    }

    private func confirmStart(vehicle: Vehicle, route: RouteInfo, trip: TripSummary, timezone: String) {
        let alert = CarPlayTemplates.startAlert(
            time: trip.fromFrequencies ? nil : Formatters.clock(trip.startsAt, timezone: timezone), route: PickerText.name(of: route),
            headsign: trip.headsign, vehicle: vehicle.id,
            onStart: { [weak self] in
                guard let self, !loading else { return }
                guard case .idle = session.phase else {
                    // A trip is already starting or running: started on the
                    // phone, most likely, while this alert sat on the car screen.
                    // Say so rather than letting the button do nothing. The alert
                    // waits for the dismissal: only one template may be presented.
                    dismissAlert { [weak self] in
                        guard let self else { return }
                        interface.presentTemplate(CarPlayTemplates.startRefusedAlert(TripSessionError.busy, vehicleID: vehicle.id) { [weak self] in self?.dismissAlert() },
                                                  animated: true, completion: nil)
                    }
                    return
                }
                // The start waits for this alert to go: a refusal that came
                // back fast would present over it, and the car shows one alert
                // at a time. A dismissal that fails leaves the alert, and its
                // Start, in place.
                dismissAlert { [weak self] in
                    guard let self else { return }
                    load {
                        try await self.session.start(vehicle: vehicle, tripID: trip.id)
                    } then: { [weak self] _ in
                        self?.popPickersToRoot()
                    } failed: { [weak self] error in
                        CarPlayTemplates.startRefusedAlert(error, vehicleID: vehicle.id) { self?.dismissAlert() }
                    }
                }
            },
            onCancel: { [weak self] in self?.dismissAlert() }
        )
        interface.presentTemplate(alert, animated: true, completion: nil)
    }

    // MARK: End

    private func confirmEnd() {
        guard let tripID = session.activeTrip?.serverTripID else { return }
        let alert = CarPlayTemplates.endTripAlert(onEnd: { [weak self] in
            self?.dismissAlert { [weak self] in self?.endTrip(tripID) }
        }, onKeepGoing: { [weak self] in
            self?.dismissAlert()
        })
        present(alert, asking: tripID)
    }

    /// Presents a question about ending trip `tripID`. The number goes with
    /// the alert, so `syncPickerNavigation` can take it down once that trip
    /// is over.
    private func present(_ alert: CPAlertTemplate, asking tripID: Int64) {
        alert.userInfo = tripID
        interface.presentTemplate(alert, animated: true) { [weak self] _, _ in
            // The trip may have ended while the alert was going up, with
            // nothing left to change and bring on another render.
            guard let self, connected else { return }
            syncPickerNavigation()
        }
    }

    /// Ends trip `tripID`, and no other: a tap that lands after it is over
    /// must not end the one started since.
    private func endTrip(_ tripID: Int64) {
        let generation = session.sessionGeneration
        Task { [weak self] in
            guard let self, let trip = session.activeTrip, trip.serverTripID == tripID else { return }
            do {
                try await DriverTips.shared.end(session)
            } catch {
                switch session.handleEndFailure(error, generation: generation, trip: trip) {
                case .ignore:
                    return
                case .reauthenticate, .retry:
                    log.error("the server did not confirm the end of the trip: \(String(describing: error), privacy: .public)")
                    guard connected else { return }
                    let alert = CarPlayTemplates.notEndedAlert(onTryAgain: { [weak self] in
                        self?.dismissAlert { [weak self] in self?.endTrip(tripID) }
                    }, onEndOnThisPhone: { [weak self] in
                        self?.dismissAlert()
                        guard let self, session.activeTrip?.serverTripID == tripID else { return }
                        DriverTips.shared.endLocally(session)
                    }, onKeepGoing: { [weak self] in
                        self?.dismissAlert()
                    })
                    present(alert, asking: tripID)
                }
            }
        }
    }
}
