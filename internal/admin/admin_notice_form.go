package admin

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// noticeFormTime is how a datetime-local input writes a time, on the page's
// clock.
const noticeFormTime = "2006-01-02T15:04"

// noticeFormChoice is one effect or cause the form offers.
type noticeFormChoice struct {
	notices.Choice
	Chosen bool
}

// noticeFormTarget is one route or stop the form offers. Value is what its
// control posts: the target as the admin API writes it.
type noticeFormTarget struct {
	Value  string
	Label  string
	Badge  tripRoute
	Chosen bool

	// What the form's map draws the target from. RouteID and StopID are the
	// target's own. TripID is a trip whose shape is the route's line, and
	// Name, Lat and Lon are the stop's.
	RouteID string
	StopID  string
	TripID  string
	Name    string
	Lat     float64
	Lon     float64
}

// noticeFormStop is a stop the form offers, with a choice for the stop
// whatever the route. A stop more than one route calls at also has a choice
// for each route alone, and so does a stop a chosen target names with its
// route, so the form shows every target a notice has.
type noticeFormStop struct {
	Name    string
	Choices []noticeFormTarget
}

// noticeFormData is the state of the notice form: a new notice, one being
// changed, or one shown as it is.
type noticeFormData struct {
	// ID is the notice being changed or shown, 0 for a new one.
	ID int64
	// stored supplies the exact times of an existing notice during editing.
	stored *notices.Notice
	// Ended is set for a notice that has ended, which is shown and not
	// changed. EndedHow says how and when an admin ended one by hand, as
	// the list does, and is empty for one that ran to its end.
	Ended    bool
	EndedHow string
	// InFeed and Why are what the feed does with a notice that has not
	// ended.
	InFeed bool
	Why    string

	Effect      string
	Cause       string
	Header      string
	Description string
	URL         string
	// StartsAt and EndsAt are as the inputs hold them. Open is "until
	// further notice".
	StartsAt string
	EndsAt   string
	Open     bool
	// Network is the notice covering every route and stop.
	Network bool
	Targets []notices.Target

	Error      string
	ErrorField string

	Language     string
	Translations []notices.Translation
}

// noticeTargetValue is t as a form control posts it.
func noticeTargetValue(t notices.Target) string {
	value, err := json.Marshal(api.NoticeTarget(t))
	if err != nil {
		// Two strings always marshal.
		panic(err)
	}
	return string(value)
}

// noticeFormFromNotice fills the form from a stored notice.
func noticeFormFromNotice(n notices.Notice, loc *time.Location) noticeFormData {
	form := noticeFormData{
		ID: n.ID, Effect: n.Effect, Cause: n.Cause, Header: n.Header, Description: n.Description, URL: n.URL,
		Language: n.Language, Translations: n.Translations,
		StartsAt: n.StartsAt.In(loc).Format(noticeFormTime), Open: n.EndsAt == nil,
	}
	if n.EndsAt != nil {
		form.EndsAt = n.EndsAt.In(loc).Format(noticeFormTime)
	}
	for _, t := range n.Targets {
		if t.Network() {
			form.Network = true
			continue
		}
		form.Targets = append(form.Targets, t)
	}
	return form
}

// noticeFormFromRequest reads the posted form.
func noticeFormFromRequest(r *http.Request) noticeFormData {
	form := noticeFormData{
		Effect: r.PostFormValue("effect"), Cause: r.PostFormValue("cause"),
		Header: r.PostFormValue("header"), Description: r.PostFormValue("description"), URL: r.PostFormValue("url"),
		Language: r.PostFormValue("language"),
		StartsAt: r.PostFormValue("starts_at"), EndsAt: r.PostFormValue("ends_at"),
		Open:    r.PostFormValue("open") != "",
		Network: r.PostFormValue("covers") == "network",
	}
	for _, value := range r.PostForm["target"] {
		var t api.NoticeTarget
		dec := json.NewDecoder(strings.NewReader(value))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&t); err != nil {
			form.Error, form.ErrorField = "One of the routes or stops could not be read. Choose them again.", "targets"
			continue
		}
		form.Targets = append(form.Targets, notices.Target(t))
	}
	languages, headers, descriptions := r.PostForm["translation_language"], r.PostForm["translation_header"], r.PostForm["translation_description"]
	if len(languages) != len(headers) || len(headers) != len(descriptions) || len(languages) > notices.MaxTranslations {
		form.Error, form.ErrorField = "The translated text could not be read.", "translations"
		return form
	}
	for i, language := range languages {
		header, description := headers[i], descriptions[i]
		if strings.TrimSpace(language) == "" && strings.TrimSpace(header) == "" && strings.TrimSpace(description) == "" {
			continue
		}
		form.Translations = append(form.Translations, notices.Translation{Language: language, Header: header, Description: description})
	}
	return form
}

// keepTimes gives req the stored notice's times where they match the fields
// shown by the form. A datetime-local input loses seconds and cannot tell
// the two occurrences of an hour apart when clocks go back.
func (f noticeFormData) keepTimes(req *api.NoticeRequest, loc *time.Location) {
	if f.stored == nil {
		return
	}
	if f.StartsAt == f.stored.StartsAt.In(loc).Format(noticeFormTime) {
		start := f.stored.StartsAt
		req.StartsAt = &start
	}
	if !f.Open && f.stored.EndsAt != nil && f.EndsAt == f.stored.EndsAt.In(loc).Format(noticeFormTime) {
		end := *f.stored.EndsAt
		req.EndsAt = &end
	}
}

// parseNoticeTime parses a datetime-local string in loc and rejects nonexistent
// wall times skipped forward by DST (which ParseInLocation silently shifts an
// hour earlier).
func parseNoticeTime(raw, field string, loc *time.Location) (time.Time, error) {
	parsed, err := time.ParseInLocation(noticeFormTime, raw, loc)
	if err != nil {
		return time.Time{}, &notices.FieldError{Field: field, Message: field + " is not a date and time"}
	}
	if parsed.In(loc).Format(noticeFormTime) != raw {
		return time.Time{}, &notices.FieldError{Field: field, Message: field + " does not occur on that date"}
	}
	return parsed, nil
}

// draft is the form as the draft the rules check. Its error is a
// *notices.FieldError.
func (f noticeFormData) draft(loc *time.Location, now time.Time) (notices.Draft, error) {
	req := api.NoticeRequest{
		Effect: f.Effect, Cause: f.Cause, Header: f.Header, Description: f.Description, URL: f.URL,
		Language: f.Language, Translations: f.Translations,
		WholeNetwork: f.Network,
	}
	if !f.Network {
		for _, t := range f.Targets {
			req.Targets = append(req.Targets, api.NoticeTarget(t))
		}
	}
	if f.StartsAt != "" {
		start, err := parseNoticeTime(f.StartsAt, "starts_at", loc)
		if err != nil {
			return notices.Draft{}, err
		}
		req.StartsAt = &start
	}
	if !f.Open {
		if f.EndsAt == "" {
			return notices.Draft{}, &notices.FieldError{Field: "ends_at", Message: "ends_at is required, unless the notice runs until further notice"}
		}
		end, err := parseNoticeTime(f.EndsAt, "ends_at", loc)
		if err != nil {
			return notices.Draft{}, err
		}
		req.EndsAt = &end
	}
	f.keepTimes(&req, loc)
	return req.Draft(now)
}

// noticeOutlook is what the form says about a notice beside its fields, before
// it is published: when it runs, what it reaches in the schedule, and what
// an admin may want to think about again. None of it stops a notice.
type noticeOutlook struct {
	Period string   `json:"period"`
	Reach  string   `json:"reach"`
	Hints  []string `json:"hints"`
}

// noticeLongRun is how long a notice runs before the form says it belongs in
// the schedule.
const noticeLongRun = 31 * 24 * time.Hour

// outlook is the form's outlook as of now. A form with no end yet is counted
// as open, so the reach is there while the rest is still being written, but
// its period says the end is missing, as publishing it would; one whose
// times cannot be read has none.
func (f noticeFormData) outlook(ix *rider.Index, now time.Time) noticeOutlook {
	out := noticeOutlook{Hints: make([]string, 0)}
	loc := pageLocation(ix)
	noEnd := f.EndsAt == "" && !f.Open
	if noEnd {
		f.Open = true
	}
	d, err := f.draft(loc, now)
	if err != nil {
		return out
	}
	period := noticePeriod(d.StartsAt, d.EndsAt, loc, now)
	switch {
	case f.EndedHow != "":
		period = f.EndedHow
	case noEnd:
		period = "from " + noticeMoment(d.StartsAt, loc, now) + ". No end yet: set Until, or tick Until further notice"
	}
	out.Period = strings.ToUpper(period[:1]) + period[1:]
	out.Reach = noticeReachWords(notices.CountReach(ix, d, now), len(d.Targets))

	if d.EndsAt != nil && d.EndsAt.Sub(d.StartsAt) > noticeLongRun {
		out.Hints = append(out.Hints, "This notice runs for more than 31 days. A change that long belongs in the schedule itself.")
	}
	if d.Effect == notices.NoService && ix != nil {
		for _, t := range d.Targets {
			switch stop, ok := ix.StopOrStation(t.StopID); {
			case t.Network():
				out.Hints = append(out.Hints, "This tells riders that nothing runs anywhere on the network.")
			case ok && t.RouteID == "" && len(stop.Routes) > 1:
				out.Hints = append(out.Hints, countOf(len(stop.Routes), "route calls", "routes call")+" at "+stop.Name+". Apps may show it closed for all of them: choose the route if only one is affected.")
			}
		}
	}
	return out
}

// noticeReachWords is a reach as the form says it. targets is how many
// targets the notice has, which tells nothing chosen yet from nothing found.
func noticeReachWords(r notices.Reach, targets int) string {
	switch {
	case targets == 0:
		return "Nothing is covered yet."
	case r.Routes == 0 && r.Stops == 0:
		return "Nothing in the schedule loaded now is covered."
	}
	trips := "about " + countOf(r.Trips, "scheduled trip", "scheduled trips")
	switch {
	case r.Trips == 0 && r.Headway:
		trips = "trips that run by headway"
	case r.Trips == 0:
		trips = "no scheduled trip"
	}
	window := " before it ends"
	switch {
	case r.Open:
		window = " a day"
	case r.Capped:
		window = " in the next " + strconv.Itoa(notices.ReachDays) + " days"
	}
	words := countOf(r.Routes, "route", "routes") + ", " + countOf(r.Stops, "stop", "stops") + " and " + trips + window + "."
	if r.Headway && r.Trips > 0 {
		words += " Trips that run by headway are not counted."
	}
	return words
}

// noticeReach answers the form's script with the outlook of the form as it
// stands, read exactly as a post to publish it would be. It changes nothing.
func (ui *AdminUI) noticeReach(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	form := noticeFormFromRequest(r)
	form.ID, _ = strconv.ParseInt(r.PostFormValue("notice_id"), 10, 64)
	now := time.Now()
	ui.loadNoticeFormTimes(&form, now)
	httpx.WriteJSON(w, http.StatusOK, form.outlook(ui.notices.Schedule(), now))
}

func (ui *AdminUI) loadNoticeFormTimes(form *noticeFormData, now time.Time) {
	if form.ID > 0 {
		if p, ok := ui.notices.Snapshot(now).Posting(form.ID); ok {
			form.stored = &p.Notice
		}
	}
}

// noticeFieldLabels is each field of a notice the rules name at the start of
// a refusal, as the form names it, and noticeTimeWords the two times
// wherever a refusal names them.
var (
	noticeFieldLabels = map[string]string{
		"header":      "the header",
		"description": "the description",
		"url":         "the link",
		"cause":       "the cause",
	}
	noticeTimeWords = strings.NewReplacer("starts_at", "the start", "ends_at", "the end")
)

// noticeFormMessage is a refusal of the rules in the form's words. The rules
// name a field as the admin API does; the form names it by its label.
func noticeFormMessage(refused *notices.FieldError) string {
	if refused.Field == "effect" {
		return "Choose what is happening."
	}
	message := noticeTimeWords.Replace(refused.Message)
	if label, ok := noticeFieldLabels[refused.Field]; ok && strings.HasPrefix(message, refused.Field+" ") {
		message = label + strings.TrimPrefix(message, refused.Field)
	}
	return strings.ToUpper(message[:1]) + message[1:] + "."
}

// noticeFormTargets is the routes and the stops the form offers, from the
// schedule ix, each marked when it is among chosen. A chosen target the
// schedule lacks is returned in gone, so the admin sees it and can take it
// off.
func noticeFormTargets(ix *rider.Index, chosen []notices.Target) (routes []noticeFormTarget, stops []noticeFormStop, gone []noticeFormTarget) {
	routes, stops, gone = make([]noticeFormTarget, 0), make([]noticeFormStop, 0), make([]noticeFormTarget, 0)
	offered := make(map[notices.Target]bool)
	offer := func(t notices.Target, label string, badge tripRoute) noticeFormTarget {
		offered[t] = true
		return noticeFormTarget{
			Value: noticeTargetValue(t), Label: label, Badge: badge, Chosen: slices.Contains(chosen, t),
			RouteID: t.RouteID, StopID: t.StopID,
		}
	}
	if ix != nil {
		lines := noticeRouteLines(ix)
		for _, route := range ix.Routes() {
			badge := newTripRoute(route)
			choice := offer(notices.Target{RouteID: route.ID}, badge.LongName, badge)
			choice.TripID = lines[route.ID]
			routes = append(routes, choice)
		}
		for _, stop := range append(ix.Stations(), ix.Stops()...) {
			name := stop.Name
			if name == "" {
				name = "Stop " + stop.ID
			}
			if len(ix.StationPlatforms(stop.ID)) > 0 {
				name += " (station platforms)"
			}
			s := noticeFormStop{Name: name, Choices: make([]noticeFormTarget, 0, len(stop.Routes)+1)}
			s.Choices = append(s.Choices, offer(notices.Target{StopID: stop.ID}, name+", every route", tripRoute{}))
			alone := slices.ContainsFunc(chosen, func(t notices.Target) bool {
				return t.StopID == stop.ID && slices.Contains(stop.Routes, t.RouteID)
			})
			if len(stop.Routes) > 1 || alone {
				for _, routeID := range stop.Routes {
					badge := routeBadge(ix, routeID)
					s.Choices = append(s.Choices, offer(notices.Target{RouteID: routeID, StopID: stop.ID}, name+", only route "+badge.Name, badge))
				}
			}
			for i := range s.Choices {
				s.Choices[i].Name, s.Choices[i].Lat, s.Choices[i].Lon = name, stop.Pos.Lat, stop.Pos.Lon
			}
			stops = append(stops, s)
		}
	}
	for _, t := range chosen {
		if !offered[t] {
			label := targetWords(t)
			gone = append(gone, noticeFormTarget{Value: noticeTargetValue(t), Label: strings.ToUpper(label[:1]) + label[1:], Chosen: true})
		}
	}
	return routes, stops, gone
}

// noticeRouteLines is, for each route, the trip whose shape the form's map
// draws as the route's line: its longest, and one the schedule gives a
// shape before one drawn through its stops.
func noticeRouteLines(ix *rider.Index) map[string]string {
	lines := make(map[string]string)
	best := make(map[string]*rider.TripInfo)
	for _, id := range ix.TripIDs() {
		trip, ok := ix.Trip(id)
		if !ok || trip.Shape == nil {
			continue
		}
		if held := best[trip.RouteID]; held == nil || noticeLineBetter(trip, held) {
			best[trip.RouteID], lines[trip.RouteID] = trip, trip.ID
		}
	}
	return lines
}

func noticeLineBetter(trip, held *rider.TripInfo) bool {
	if trip.ShapeFromStops != held.ShapeFromStops {
		return held.ShapeFromStops
	}
	return trip.Shape.Length > held.Shape.Length
}

func noticeFormChoices(choices []notices.Choice, chosen string) []noticeFormChoice {
	out := make([]noticeFormChoice, len(choices))
	for i, c := range choices {
		out[i] = noticeFormChoice{Choice: c, Chosen: c.Value == chosen}
	}
	return out
}

type translationField struct {
	notices.Translation
	Number int
}

func noticeTranslationFields(translations []notices.Translation, readOnly bool) []translationField {
	count := len(translations)
	if !readOnly {
		count = notices.MaxTranslations
	}
	fields := make([]translationField, count)
	for i := range fields {
		fields[i].Number = i + 1
		if i < len(translations) {
			fields[i].Translation = translations[i]
		}
	}
	return fields
}

// renderNoticeForm renders the form with what the schedule offers.
func (ui *AdminUI) renderNoticeForm(w http.ResponseWriter, r *http.Request, status int, form noticeFormData) {
	ix := ui.notices.Schedule()
	if form.Cause == "" {
		form.Cause = notices.UnknownCause
	}
	routes, stops, gone := noticeFormTargets(ix, form.Targets)
	var scheduleLanguage string
	if ix != nil {
		scheduleLanguage = ix.Language()
	}
	title := "Rider notice"
	switch {
	case auth.IsViewer(r) || form.Ended:
	case form.ID != 0:
		title = "Edit notice"
	default:
		title = "New notice"
	}
	ui.renderAdmin(w, r, status, "notice_form.html", map[string]interface{}{
		"Title":            title,
		"Page":             "notices",
		"Form":             form,
		"Effects":          noticeFormChoices(notices.Effects, form.Effect),
		"Causes":           noticeFormChoices(notices.Causes, form.Cause),
		"Routes":           routes,
		"Stops":            stops,
		"Gone":             gone,
		"NoSchedule":       ix == nil,
		"MapFile":          ui.mapFile,
		"Outlook":          form.outlook(ix, time.Now()),
		"Timezone":         pageLocation(ix).String(),
		"MaxHeader":        notices.MaxHeaderLength,
		"MaxDescription":   notices.MaxDescriptionLength,
		"MaxURL":           notices.MaxURLLength,
		"MaxLanguage":      notices.MaxLanguageTagLength,
		"ScheduleLanguage": scheduleLanguage,
		"TranslatedText":   noticeTranslationFields(form.Translations, form.Ended || auth.IsViewer(r)),
	})
}

// noticeNewPage renders the form for a new notice: empty, or with ?from=N
// filled from notice N, ended or not, with no times, which is how a notice
// is used again.
func (ui *AdminUI) noticeNewPage(w http.ResponseWriter, r *http.Request) {
	var form noticeFormData
	if raw := r.URL.Query().Get("from"); raw != "" {
		n, ok := ui.noticeByID(w, r, raw, "notice new")
		if !ok {
			return
		}
		form = noticeFormFromNotice(*n, pageLocation(ui.notices.Schedule()))
		form.ID, form.StartsAt, form.EndsAt, form.Open = 0, "", "", false
	}
	ui.renderNoticeForm(w, r, http.StatusOK, form)
}

// noticeByID reads the notice the id names, having answered when it could
// not: 404 for an id that is no notice's.
func (ui *AdminUI) noticeByID(w http.ResponseWriter, r *http.Request, raw, action string) (*notices.Notice, bool) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return nil, false
	}
	n, err := ui.noticeStore.GetNotice(r.Context(), id)
	if errors.Is(err, store.ErrNoticeNotFound) {
		http.NotFound(w, r)
		return nil, false
	}
	if err != nil {
		slog.Error(action+": get notice", "notice_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return nil, false
	}
	return n, true
}

// noticeEditPage renders a notice in the form: to change it while it has not
// ended, and as it was once it has.
func (ui *AdminUI) noticeEditPage(w http.ResponseWriter, r *http.Request) {
	n, ok := ui.noticeByID(w, r, r.PathValue("id"), "notice edit")
	if !ok {
		return
	}
	now := time.Now()
	ix := ui.notices.Schedule()
	loc := pageLocation(ix)
	form := noticeFormFromNotice(*n, loc)
	form.Ended = n.Over(now)
	if !form.Ended {
		form.stored = n
	}
	if n.EndedAt != nil {
		// It ended when the admin ended it, whatever end it was given: one
		// with none would read as still open, and one with a later end as
		// having run to it.
		form.EndedHow = noticeEndedByHand(*n) + ", " + noticeMoment(*n.EndedAt, loc, now)
		form.EndsAt, form.Open = n.EndedAt.In(loc).Format(noticeFormTime), false
	}
	if p, onBoard := ui.notices.Snapshot(now).Posting(n.ID); onBoard {
		form.InFeed, form.Why = p.InFeed(), noticeWhy(&p, ix)
	}
	ui.renderNoticeForm(w, r, http.StatusOK, form)
}

// noticeSave is the two posts of the form. It checks the form with the
// rules the admin API uses (api.NoticeRequest.Draft and notices.Validate) and
// writes through the board, so the feed has the notice from its next fetch.
// A refused form is shown again as it was sent, with a 422.
func (ui *AdminUI) noticeSave(w http.ResponseWriter, r *http.Request, id int64) {
	if err := r.ParseForm(); err != nil {
		ui.renderNoticeForm(w, r, http.StatusBadRequest, noticeFormData{ID: id, Error: "Invalid form submission."})
		return
	}
	form := noticeFormFromRequest(r)
	form.ID = id
	now := time.Now()
	ui.loadNoticeFormTimes(&form, now)
	if form.Error != "" {
		ui.renderNoticeForm(w, r, http.StatusUnprocessableEntity, form)
		return
	}
	loc := pageLocation(ui.notices.Schedule())
	draft, err := form.draft(loc, now)
	var n *notices.Notice
	if err == nil {
		if id == 0 {
			n, err = ui.notices.Publish(r.Context(), ui.noticeStore, draft, now)
		} else {
			n, err = ui.notices.Change(r.Context(), ui.noticeStore, id, draft, now)
		}
	}
	var refused *notices.FieldError
	switch {
	case errors.As(err, &refused):
		form.Error, form.ErrorField = noticeFormMessage(refused), refused.Field
		ui.renderNoticeForm(w, r, http.StatusUnprocessableEntity, form)
		return
	case errors.Is(err, store.ErrNoticeNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, store.ErrNoticeEnded):
		setFlash(w, "notice_already_ended")
		http.Redirect(w, r, "/admin/notices", http.StatusSeeOther)
		return
	case err != nil:
		slog.Error("notice save: write notice", "notice_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if id == 0 {
		slog.Info("rider notice published", "notice_id", n.ID, "effect", n.Effect, "targets", len(n.Targets), "admin_sub", api.AdminSub(r))
		setFlash(w, "notice_published")
	} else {
		slog.Info("rider notice changed", "notice_id", n.ID, "admin_sub", api.AdminSub(r))
		setFlash(w, "notice_changed")
	}
	http.Redirect(w, r, noticesURLAfter(n.ID), http.StatusSeeOther)
}

func (ui *AdminUI) noticeCreate(w http.ResponseWriter, r *http.Request) { ui.noticeSave(w, r, 0) }

func (ui *AdminUI) noticeUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	ui.noticeSave(w, r, id)
}

// noticeEnd ends a notice now, from its row or its page.
func (ui *AdminUI) noticeEnd(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	_, err = ui.notices.End(r.Context(), ui.noticeStore, id, time.Now())
	switch {
	case err == nil:
		slog.Info("rider notice ended", "notice_id", id, "admin_sub", api.AdminSub(r))
		setFlash(w, "notice_ended")
		http.Redirect(w, r, noticesURLAfter(id)+"#ended", http.StatusSeeOther)
		return
	case errors.Is(err, store.ErrNoticeEnded):
		setFlash(w, "notice_already_ended")
	case errors.Is(err, store.ErrNoticeNotFound):
		http.NotFound(w, r)
		return
	default:
		slog.Error("notice end: end notice", "notice_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/notices", http.StatusSeeOther)
}

// noticeEditURL is the page of the notice with the id.
func noticeEditURL(id int64) string {
	return "/admin/notices/" + strconv.FormatInt(id, 10) + "/edit"
}

// noticeAgainURL is the form for a new notice filled from the one with the
// id.
func noticeAgainURL(id int64) string {
	return "/admin/notices/new?" + url.Values{"from": {strconv.FormatInt(id, 10)}}.Encode()
}
