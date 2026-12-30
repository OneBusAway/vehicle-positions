package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests keep openapi.yaml in lock-step with the server. Every assertion
// compares the spec against something derived from Go source: the routes
// registered on the mux, the middleware wrapping each handler, or the
// validation constants in handlers.go. Assertions that would only restate what
// the spec's author typed into the YAML are deliberately absent — they can
// only fail when someone edits openapi.yaml, which is not drift.
//
// Prose is out of reach of all of this. Descriptions still have to be read
// against the handlers by hand.
// htmlUIRoutes are the server-rendered admin UI routes — the pages and form
// posts registered by admin.RegisterAdminUI in
// internal/admin/admin_page_handlers.go, plus the static asset mount. They serve HTML and assets rather than the JSON API, so
// openapi.yaml does not describe them.
//
// They are excluded by name rather than by scanning main.go alone, so that
// adding a server-rendered route fails TestOpenAPI_AllRoutesDocumented until
// someone decides whether it belongs in the spec.
var htmlUIRoutes = map[string]struct{}{
	"GET /static/":                                       {},
	"GET /admin":                                         {},
	"GET /admin/{$}":                                     {},
	"GET /admin/login":                                   {},
	"POST /admin/login":                                  {},
	"POST /admin/logout":                                 {},
	"GET /admin/dashboard":                               {},
	"GET /admin/more":                                    {},
	"GET /admin/":                                        {},
	"GET /admin/map":                                     {},
	"GET /admin/alerts":                                  {},
	"GET /admin/alerts/cleared.csv":                      {},
	"POST /admin/alerts/webhooks/retry-all":              {},
	"POST /admin/alerts/webhooks/test":                   {},
	"GET /admin/alerts/webhooks/{id}":                    {},
	"POST /admin/alerts/webhooks/{id}/retry":             {},
	"GET /admin/trips":                                   {},
	"GET /admin/trips/{id}":                              {},
	"GET /admin/reports":                                 {},
	"GET /admin/reports/drivers":                         {},
	"GET /admin/reports/drivers/{id}":                    {},
	"GET /admin/health":                                  {},
	"GET /admin/health/hourly.csv":                       {},
	"GET /admin/rider":                                   {},
	"POST /admin/trips/{id}/end":                         {},
	"GET /admin/api-keys":                                {},
	"POST /admin/api-keys":                               {},
	"POST /admin/api-keys/{id}/deactivate":               {},
	"GET /admin/audit":                                   {},
	"GET /admin/notices":                                 {},
	"GET /admin/notices/new":                             {},
	"POST /admin/notices":                                {},
	"POST /admin/notices/reach":                          {},
	"GET /admin/notices/{id}/edit":                       {},
	"GET /admin/notices/{id}/print":                      {},
	"POST /admin/notices/{id}":                           {},
	"POST /admin/notices/{id}/end":                       {},
	"GET /admin/vehicles":                                {},
	"GET /admin/vehicles/new":                            {},
	"POST /admin/vehicles":                               {},
	"GET /admin/vehicles/{id}/edit":                      {},
	"POST /admin/vehicles/{id}":                          {},
	"POST /admin/vehicles/{id}/activate":                 {},
	"POST /admin/vehicles/{id}/deactivate":               {},
	"GET /admin/users":                                   {},
	"GET /admin/users/assignments.csv":                   {},
	"GET /admin/users/new":                               {},
	"POST /admin/users":                                  {},
	"GET /admin/users/{id}/edit":                         {},
	"POST /admin/users/{id}":                             {},
	"POST /admin/users/{id}/activate":                    {},
	"POST /admin/users/{id}/deactivate":                  {},
	"POST /admin/users/{id}/vehicles":                    {},
	"POST /admin/users/{id}/vehicles/{vehicleID}/remove": {},
	"GET /admin/driver-setup":                            {},
	"GET /admin/import/{kind}":                           {},
	"GET /admin/import/{kind}/template.csv":              {},
	"POST /admin/import/{kind}":                          {},
	"POST /admin/import/{kind}/confirm":                  {},
}

// scrapeRoutes are routes for a monitoring system rather than an API client:
// GET /metrics answers in the Prometheus text format, which Prometheus
// defines, behind a token that is none of the spec's security schemes. They
// are withheld from openapi.yaml by name, like htmlUIRoutes, and documented in
// docs/deployment.md instead.
var scrapeRoutes = map[string]struct{}{
	"GET /metrics": {},
}

// schemaStructs pairs a response schema with the Go struct whose JSON encoding
// it describes. TestOpenAPI_SchemaPropertiesMatchStructs holds each pair to its
// struct's tags — the check that would have caught `User.active` when #92 added
// the field and this spec did not follow.
//
// Only response schemas belong here. Request schemas describe what a client may
// send, which is not always the same shape the server decodes into.
var schemaStructs = map[string]string{
	"User":                 "UserResponse",
	"Vehicle":              "VehicleResponse",
	"UserList":             "userListResponse",
	"VehicleList":          "vehicleListResponse",
	"Trip":                 "TripResponse",
	"TripSummary":          "TripSummary",
	"MyTrip":               "myTrip",
	"MyTripList":           "myTripListResponse",
	"Assignment":           "AssignmentResponse",
	"LiveVehicles":         "liveVehiclesResponse",
	"LiveVehicleEntry":     "liveVehicleEntry",
	"TripList":             "tripListResponse",
	"TripTrail":            "tripTrailResponse",
	"TripTrailPoint":       "tripTrailPoint",
	"LocationHistory":      "locationHistoryResponse",
	"LocationHistoryEntry": "locationEntry",
	"AlertList":            "alertListResponse",
	"Alert":                "AlertEntry",
	"AlertAhead":           "AlertAhead",
	"ServiceReport":        "ServiceReport",
	"RouteServiceReport":   "RouteReport",
	"ScheduledTripReport":  "TripReport",
	"ServiceReportRun":     "TripRun",
	"FeedHealth":           "FeedHealthResponse",
	"FeedHealthPeriod":     "HealthPeriod",
	"FeedHealthMinute":     "HealthMinute",
	"FeedHealthHour":       "HealthHour",
	"ReportOutcomes":       "ReportOutcomes",
	"FeedOutcomes":         "FeedOutcomes",

	// A service report's trips run from frequencies.txt, the gaps between
	// their vehicles, and its day added up by driver; and the driver report.
	"ServiceReportFrequencies":     "TripFrequencies",
	"ServiceReportFrequencyWindow": "FrequencyWindow",
	"ServiceReportGaps":            "DirectionGaps",
	"ServiceReportDriver":          "DriverReport",
	"ServiceReportDriverRoute":     "DriverRouteReport",
	"DriverReport":                 "DriverPeriodReport",
	"DriverReportDriver":           "DriverPeriod",
	"DriverReportComparison":       "DriverComparison",
	"DriverReportRoute":            "DriverRoutePeriod",
	"DriverReportDay":              "DriverDayPeriod",

	// Rider mode (#94).
	"RiderRegisterResponse": "riderRegisterResponse",
	"StartRideResponse":     "startRideResponse",
	"RideDestination":       "rideDestination",
	"PositionsResponse":     "positionsResponse",
	"EndRideResponse":       "endRideResponse",
	"RideSummary":           "rideSummaryJSON",
	"TripCoverage":          "tripStatusResponse",
	"RiderStatus":           "RiderStatusResponse",
	"RiderGTFSStatus":       "RiderGTFSStatus",
	"RiderFeedStatus":       "RiderFeedStatus",
	"RiderTierCounts":       "RiderTierCounts",
	"RiderRideCounts":       "RiderRideCounts",
	"AdminRides":            "adminRidesResponse",
	"AdminRide":             "adminRideEntry",

	// Feed API keys and the GTFS catalog.
	"APIKey":             "APIKey",
	"APIKeyList":         "apiKeyListResponse",
	"Notice":             "noticeResponse",
	"NoticeList":         "noticeListResponse",
	"NoticeTarget":       "NoticeTarget",
	"CatalogRoutes":      "catalogRoutesResponse",
	"CatalogRoute":       "catalogRoute",
	"CatalogRouteTrips":  "catalogRouteTripsResponse",
	"CatalogTripSummary": "catalogTripSummary",
	"CatalogTrip":        "catalogTripResponse",
	"CatalogTripRoute":   "catalogTripRoute",
	"CatalogShape":       "catalogShape",
	"CatalogStop":        "catalogStop",
	"CatalogThresholds":  "catalogThresholds",

	// Refresh tokens. LoginResponse is pinned here so the deprecated `token`
	// alias cannot quietly disappear from the spec while the server still
	// sends it.
	"LoginResponse": "LoginResponse",

	// Where the driver app downloads its offline street map.
	"Agency":    "agencyResponse",
	"MapConfig": "mapConfigResponse",

	// The audit log.
	"AuditLog":   "auditListResponse",
	"AuditEntry": "auditEntryResponse",
}

// requestSchemaStructs pairs a request schema with the Go struct the handler
// decodes it into. Only the property set is compared, not `required`: a request
// schema's `required` reflects what the handler validates, which the struct
// cannot express — an optional field and a mandatory one look identical in Go.
//
// The property set is still worth pinning, because every one of these schemas
// sets additionalProperties: false to mirror DisallowUnknownFields. A field the
// server accepts but the spec omits makes a spec-following client unable to
// send it at all.
var requestSchemaStructs = map[string]string{
	"LocationReport":          "LocationReport",
	"LocationHistoryRequest":  "LocationHistoryRequest",
	"HistoryPoint":            "HistoryPoint",
	"UpsertVehicleRequest":    "UpsertVehicleRequest",
	"StartTripRequest":        "StartTripRequest",
	"EndTripRequest":          "EndTripRequest",
	"CreateAssignmentRequest": "AssignmentRequest",
	"CreateAPIKeyRequest":     "CreateAPIKeyRequest",
	"NoticeRequest":           "NoticeRequest",
	"RiderRegisterRequest":    "riderRegisterRequest",
	"StartRideRequest":        "startRideRequest",
	"PositionsRequest":        "positionsRequest",
	"PositionUpload":          "positionUpload",
	"EndRideRequest":          "endRideRequest",
	"CreateUserRequest":       "CreateUserRequest",
	"UpdateUserRequest":       "UpdateUserRequest",
	"LoginRequest":            "LoginRequest",
	"RefreshRequest":          "RefreshRequest",
	"ChangePasswordRequest":   "ChangePasswordRequest",
}

// operationMethods are the path-item fields that describe an operation. Every
// other key under a path ("parameters", "summary", …) must be ignored.
var operationMethods = map[string]struct{}{
	"get": {}, "put": {}, "post": {}, "delete": {},
	"options": {}, "head": {}, "patch": {}, "trace": {},
}

// registeredRoute is one mux registration found in the server's Go source,
// together with the middleware wrapping its handler. auth is set for both
// staff doors, auth.RequireAuth and auth.RequireDriverAPI, and driverAPI for
// the second, which auth.RequireDriverReports is too.
type registeredRoute struct {
	method, path string
	source       string
	auth         bool
	driverAPI    bool
	admin        bool
	rider        bool
	apiKey       bool
}

func (r registeredRoute) String() string { return r.method + " " + r.path }

// extractRegisteredRoutes parses every non-test Go file in this module and
// returns the routes they register.
//
// It walks the AST rather than grepping the source, so a `mux.Handle(` inside a
// comment or an unrelated string cannot invent a phantom route, and a
// registration whose pattern is not a literal string is reported loudly instead
// of slipping past unseen. Walking the whole module rather than just main.go
// means routes registered elsewhere — admin.RegisterAdminUI in
// internal/admin/admin_page_handlers.go, today — are visible too, and a future move into a
// subpackage would not blind the guard.
// moduleFiles parses every non-test Go file in this module. rootOnly restricts
// the result to the server package in this directory, which matters when
// a name is only unique there — cmd/ridersim declares its own
// startRideResponse and positionsResponse for talking to this API.
func moduleFiles(t *testing.T, rootOnly bool) (*token.FileSet, []*ast.File) {
	t.Helper()

	fileSet := token.NewFileSet()
	var files []*ast.File

	root := repoRoot
	if rootOnly {
		root = "."
	}
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == root {
				return nil
			}
			if rootOnly {
				return filepath.SkipDir
			}
			return skipNonModuleDir(path, entry)
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		parsed, err := parser.ParseFile(fileSet, path, nil, parser.SkipObjectResolution)
		require.NoErrorf(t, err, "parsing %s", path)
		files = append(files, parsed)
		return nil
	})
	require.NoError(t, walkErr)
	require.NotEmpty(t, files, "expected Go sources in the module")

	return fileSet, files
}

func extractRegisteredRoutes(t *testing.T) []registeredRoute {
	t.Helper()

	routes := make([]registeredRoute, 0, len(htmlUIRoutes))

	fileSet, files := moduleFiles(t, false)
	scopes := resolveMiddleware(files)

	for function, scope := range scopes {
		ast.Inspect(function, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			registrar, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (registrar.Sel.Name != "Handle" && registrar.Sel.Name != "HandleFunc") {
				return true
			}

			source := fileSet.Position(call.Pos()).String()
			pattern, ok := stringLiteral(call.Args[0])
			require.Truef(t, ok,
				"%s: mux route pattern is not a literal string, so the drift guard cannot read the route", source)

			method, path, ok := strings.Cut(pattern, " ")
			require.Truef(t, ok, "%s: route pattern %q has no HTTP method prefix", source, pattern)

			driverAPI := wrappedBy(call.Args[1], scope, "RequireDriverAPI") || wrappedBy(call.Args[1], scope, "RequireDriverReports")
			routes = append(routes, registeredRoute{
				method:    method,
				path:      path,
				source:    source,
				auth:      driverAPI || wrappedBy(call.Args[1], scope, "RequireAuth"),
				driverAPI: driverAPI,
				admin:     wrappedBy(call.Args[1], scope, "RequireAdmin"),
				rider:     wrappedBy(call.Args[1], scope, "RequireRider"),
				apiKey:    wrappedBy(call.Args[1], scope, "RequireAPIKey"),
			})
			return true
		})
	}

	require.NotEmpty(t, routes, "expected mux route registrations in the server source")
	return routes
}

// skipNonModuleDir keeps the walk inside this module. It skips hidden
// directories, testdata, and — the one that matters — any directory carrying
// its own go.mod: a nested module is a separate build whose routes are not
// ours to document, and a developer checkout sitting in the tree should not be
// able to fail this suite.
func skipNonModuleDir(dir string, entry fs.DirEntry) error {
	if strings.HasPrefix(entry.Name(), ".") || entry.Name() == "testdata" {
		return filepath.SkipDir
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		return filepath.SkipDir
	}
	return nil
}

// apiRoutes returns the registered routes openapi.yaml is expected to document,
// i.e. everything but the server-rendered admin UI.
func apiRoutes(t *testing.T) []registeredRoute {
	t.Helper()

	all := extractRegisteredRoutes(t)

	// A route can be registered more than once behind different middleware —
	// newMux mounts the feed with auth.RequireAPIKey or bare depending on
	// FEED_AUTH_ENABLED. Merge those into one route that carries every
	// middleware any branch applies, so the spec is held to the guarded form.
	merged := make(map[string]registeredRoute, len(all))
	order := make([]string, 0, len(all))
	for _, route := range all {
		if _, isUI := htmlUIRoutes[route.String()]; isUI {
			continue
		}
		if _, isScrape := scrapeRoutes[route.String()]; isScrape {
			continue
		}
		key := route.String()
		existing, seen := merged[key]
		if !seen {
			merged[key] = route
			order = append(order, key)
			continue
		}
		existing.auth = existing.auth || route.auth
		existing.driverAPI = existing.driverAPI || route.driverAPI
		existing.admin = existing.admin || route.admin
		existing.rider = existing.rider || route.rider
		existing.apiKey = existing.apiKey || route.apiKey
		merged[key] = existing
	}

	api := make([]registeredRoute, 0, len(order))
	for _, key := range order {
		api = append(api, merged[key])
	}

	require.NotEmpty(t, api, "expected JSON API routes outside the admin UI")
	return api
}

func stringLiteral(expr ast.Expr) (string, bool) {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	if err != nil {
		return "", false
	}
	return value, true
}

// middlewareConstructors are the functions that build an auth middleware. A
// route is classified by which of these produced the wrapper around its
// handler, not by what the local variable happens to be called.
var middlewareConstructors = map[string]struct{}{
	"RequireAuth": {}, "RequireDriverAPI": {}, "RequireDriverReports": {}, "RequireAdmin": {}, "RequireRider": {}, "RequireAPIKey": {},
}

// middlewareConstructor is which of middlewareConstructors a call is to, as
// the server writes it: auth.RequireAuth(...) and the rest.
func middlewareConstructor(call *ast.CallExpr) (string, bool) {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "auth" {
		return "", false
	}
	_, isMiddleware := middlewareConstructors[selector.Sel.Name]
	return selector.Sel.Name, isMiddleware
}

// middlewareScope maps the identifiers naming an auth middleware inside one
// function to the constructor that produced each.
type middlewareScope map[string]string

// resolveMiddleware works out, for every function in the module, which
// identifiers hold an auth middleware.
//
// An identifier acquires one two ways. By assignment — `authMiddleware :=
// auth.RequireAuth(jwtSecret)` in newMux, `riderAuth :=
// auth.RequireRider(s.jwtSecret)` in api.RegisterRiderRoutes. Or by parameter:
// newMux calls `api.RegisterGTFSRoutes(mux, authMiddleware, catalog)`, and the
// callee knows that same middleware as `auth`.
//
// Following both matters because the alternative is silently wrong in the
// dangerous direction: an unresolved identifier looks like no middleware at
// all, so an authenticated route would be documented as public.
func resolveMiddleware(files []*ast.File) map[*ast.FuncDecl]middlewareScope {
	scopes := make(map[*ast.FuncDecl]middlewareScope)
	byName := make(map[string]*ast.FuncDecl)

	for _, file := range files {
		for _, decl := range file.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			scopes[function] = make(middlewareScope)
			if function.Recv == nil {
				byName[function.Name.Name] = function
			}
		}
	}

	// Assignments first: a call site can only pass on a middleware its own
	// function already resolved.
	for function, scope := range scopes {
		ast.Inspect(function, func(node ast.Node) bool {
			assign, ok := node.(*ast.AssignStmt)
			if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
				return true
			}
			name, ok := assign.Lhs[0].(*ast.Ident)
			if !ok {
				return true
			}
			if constructor, ok := constructorOf(assign.Rhs[0], nil); ok {
				scope[name.Name] = constructor
			}
			return true
		})
	}

	// Then parameters, resolved from each call site.
	for caller, callerScope := range scopes {
		ast.Inspect(caller, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			var name string
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				name = fn.Name
			case *ast.SelectorExpr:
				// A call into another of the module's packages, such as
				// api.RegisterGTFSRoutes.
				name = fn.Sel.Name
			default:
				return true
			}
			callee, ok := byName[name]
			if !ok || callee.Type.Params == nil {
				return true
			}

			position := 0
			for _, field := range callee.Type.Params.List {
				for _, param := range field.Names {
					if position < len(call.Args) && isMiddlewareType(field.Type) {
						if constructor, ok := constructorOf(call.Args[position], callerScope); ok {
							scopes[callee][param.Name] = constructor
						}
					}
					position++
				}
			}
			return true
		})
	}

	return scopes
}

// constructorOf reports which middleware constructor an expression yields,
// either by calling one directly or by naming an identifier already resolved
// to one.
func constructorOf(expr ast.Expr, scope middlewareScope) (string, bool) {
	switch value := expr.(type) {
	case *ast.CallExpr:
		return middlewareConstructor(value)
	case *ast.Ident:
		if constructor, ok := scope[value.Name]; ok {
			return constructor, true
		}
	}
	return "", false
}

// isMiddlewareType reports whether a parameter is declared as
// func(http.Handler) http.Handler — the shape every wrapper in this codebase
// takes.
func isMiddlewareType(expr ast.Expr) bool {
	signature, ok := expr.(*ast.FuncType)
	if !ok || signature.Params == nil || len(signature.Params.List) != 1 {
		return false
	}
	if signature.Results == nil || len(signature.Results.List) != 1 {
		return false
	}
	return isHTTPHandler(signature.Params.List[0].Type) && isHTTPHandler(signature.Results.List[0].Type)
}

func isHTTPHandler(expr ast.Expr) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Handler" {
		return false
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && pkg.Name == "http"
}

// wrappedBy reports whether the handler argument of a mux registration is
// wrapped, at any depth, in a middleware built by the named constructor —
// newMux composes them as authMiddleware(adminMiddleware(handler)).
func wrappedBy(handler ast.Expr, scope middlewareScope, constructor string) bool {
	wrapped := false
	ast.Inspect(handler, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if direct, ok := middlewareConstructor(call); ok && direct == constructor {
			wrapped = true
			return false
		}
		if name, ok := call.Fun.(*ast.Ident); ok && scope[name.Name] == constructor {
			wrapped = true
			return false
		}
		return true
	})
	return wrapped
}

func isEmptyList(value any) bool {
	list, ok := value.([]any)
	return ok && len(list) == 0
}

// declaresScheme reports whether an operation's security block requires the
// named scheme.
func declaresScheme(value any, scheme string) bool {
	requirements, ok := value.([]any)
	if !ok {
		return false
	}
	for _, requirement := range requirements {
		entry, ok := requirement.(map[string]any)
		if !ok {
			continue
		}
		if _, named := entry[scheme]; named {
			return true
		}
	}
	return false
}

// TestOpenAPI_AllRoutesDocumented is the primary drift guard: every route the
// server registers must have a matching path and method in the spec. Adding an
// endpoint without documenting it fails here.
func TestOpenAPI_AllRoutesDocumented(t *testing.T) {
	t.Parallel()
	spec := apitest.LoadOpenAPISpec(t)

	for _, route := range apiRoutes(t) {
		if _, ok := spec.Paths[route.path]; !ok {
			t.Errorf("%s registers %s but openapi.yaml has no entry for this path", route.source, route)
			continue
		}
		if _, ok := spec.Operation(route.path, route.method); !ok {
			t.Errorf("%s registers %s but openapi.yaml does not document this method", route.source, route)
		}
	}
}

// TestOpenAPI_NoExtraRoutes is the inverse guard: the spec must not describe
// endpoints the server no longer serves.
func TestOpenAPI_NoExtraRoutes(t *testing.T) {
	t.Parallel()
	spec := apitest.LoadOpenAPISpec(t)

	registered := make(map[string]struct{})
	for _, route := range apiRoutes(t) {
		registered[strings.ToLower(route.method)+" "+route.path] = struct{}{}
	}

	for path, pathItem := range spec.Paths {
		for field := range pathItem {
			if _, isOperation := operationMethods[field]; !isOperation {
				continue
			}
			if _, ok := registered[field+" "+path]; !ok {
				t.Errorf("openapi.yaml documents %s %s but no Go source registers this route",
					strings.ToUpper(field), path)
			}
		}
	}
}

// TestOpenAPI_AuthRequirementsMatchCode ties each operation's security block to
// the middleware actually wrapping its handler, so moving a route behind
// auth.RequireAuth — or out from behind it — without touching the spec fails
// here.
func TestOpenAPI_AuthRequirementsMatchCode(t *testing.T) {
	t.Parallel()
	spec := apitest.LoadOpenAPISpec(t)

	for _, route := range apiRoutes(t) {
		operation, ok := spec.Operation(route.path, route.method)
		if !ok {
			continue // Reported by TestOpenAPI_AllRoutesDocumented.
		}

		security, overridden := operation["security"]

		switch {
		case route.apiKey:
			// The feed is mounted behind auth.RequireAPIKey only when
			// FEED_AUTH_ENABLED is set, so the spec documents the guarded
			// form and says when it applies.
			assert.Truef(t, overridden && declaresScheme(security, "apiKey"),
				"%s wraps %s in auth.RequireAPIKey, so the spec must declare `security: [{apiKey: []}]`",
				route.source, route)
			assert.Containsf(t, operation["responses"], "401",
				"%s wraps %s in auth.RequireAPIKey, so the spec must document a 401 response", route.source, route)
			assert.Containsf(t, operation["responses"], "500",
				"%s wraps %s in auth.RequireAPIKey, which fails with 500 when the key lookup does, so the spec must document a 500 response",
				route.source, route)

		case route.rider:
			// The rider API carries its own token: auth.RequireRider accepts a
			// JWT with the rider role, not the driver/admin one the global
			// scheme describes, so these operations must name riderAuth
			// explicitly.
			assert.Truef(t, overridden && declaresScheme(security, "riderAuth"),
				"%s wraps %s in auth.RequireRider, so the spec must declare `security: [{riderAuth: []}]`",
				route.source, route)
			assert.Containsf(t, operation["responses"], "401",
				"%s wraps %s in auth.RequireRider, so the spec must document a 401 response", route.source, route)
			assert.Containsf(t, operation["responses"], "403",
				"%s wraps %s in auth.RequireRider, which rejects a non-rider role, so the spec must document a 403 response",
				route.source, route)
			assert.Containsf(t, operation["responses"], "500",
				"%s wraps %s in auth.RequireRider, which fails with 500 when the revocation lookup does, so the spec must document a 500 response",
				route.source, route)

		case route.auth:
			assert.Falsef(t, overridden,
				"%s wraps %s in auth.RequireAuth, so the spec must inherit the global bearerAuth requirement rather than override security",
				route.source, route)
			assert.Containsf(t, operation["responses"], "401",
				"%s wraps %s in auth.RequireAuth, so the spec must document a 401 response", route.source, route)
			// auth.RequireAuth admits only the staff roles, so a valid token with
			// any other role — a rider token, handed out anonymously — is a
			// 403 rather than a 401. auth.RequireDriverAPI refuses a viewer's the
			// same way.
			assert.Containsf(t, operation["responses"], "403",
				"%s wraps %s in auth.RequireAuth, which rejects a non-staff role, so the spec must document a 403 response",
				route.source, route)
			// Since #98 the token is checked against the revocation list, and a
			// failed lookup is a 500 — failing closed rather than letting a
			// possibly-revoked token through.
			assert.Containsf(t, operation["responses"], "500",
				"%s wraps %s in auth.RequireAuth, which fails with 500 when the revocation lookup does, so the spec must document a 500 response",
				route.source, route)

		default:
			assert.Truef(t, overridden && isEmptyList(security),
				"%s registers %s behind no auth middleware, so the spec must opt out with `security: []`",
				route.source, route)
		}
	}
}

// TestOpenAPI_AdminRoutesDocumentForbidden asserts that every route behind
// auth.RequireAdmin documents the 403 it can return. This is the check that would
// have caught the spec's stale "the admin-role check is missing from the
// handler" notes: the moment adminMiddleware was applied to the user routes,
// the spec owed a 403.
//
// Only the positive direction is asserted. A handler may return 403 for its own
// reasons — POST /api/v1/trips/start does, when the driver is not assigned to
// the vehicle — so documenting 403 without adminMiddleware is not an error.
func TestOpenAPI_AdminRoutesDocumentForbidden(t *testing.T) {
	t.Parallel()
	spec := apitest.LoadOpenAPISpec(t)

	for _, route := range apiRoutes(t) {
		if !route.admin {
			continue
		}
		operation, ok := spec.Operation(route.path, route.method)
		if !ok {
			continue // Reported by TestOpenAPI_AllRoutesDocumented.
		}
		assert.Containsf(t, operation["responses"], "403",
			"%s wraps %s in adminMiddleware, so the spec must document a 403 response", route.source, route)
	}
}

// TestOpenAPI_VehicleIDSchemaIsSingleSource fails if any node other than the
// VehicleID schema itself carries the vehicle-id pattern. Without it a new
// endpoint could inline the constraints again and drift independently of
// handlers.go, which is the whole reason the shared schema exists — the check
// above only looks at the locations it is told about.
func TestOpenAPI_VehicleIDSchemaIsSingleSource(t *testing.T) {
	t.Parallel()
	spec := apitest.LoadOpenAPISpec(t)

	pattern := model.VehicleIDPattern.String()
	for location, node := range spec.Mappings() {
		if location == apitest.VehicleIDSchemaRef {
			continue
		}
		assert.NotEqualf(t, pattern, node["pattern"],
			"%s inlines the vehicle-id pattern; reference %s instead so the constraints live in one place",
			location, apitest.VehicleIDSchemaRef)
	}
}

// TestOpenAPI_AllRefsResolve follows every $ref in the document. The spec leans
// hard on shared components, and a mistyped pointer is still valid YAML.
func TestOpenAPI_AllRefsResolve(t *testing.T) {
	t.Parallel()
	spec := apitest.LoadOpenAPISpec(t)

	mappings := spec.Mappings()
	references := 0
	for location, node := range mappings {
		reference, ok := node["$ref"].(string)
		if !ok {
			continue
		}
		references++
		_, resolved := mappings[reference]
		assert.Truef(t, resolved, "%s references %s, which does not exist", location, reference)
	}

	require.NotZero(t, references, "expected the spec to use $ref")
}

// TestOpenAPI_HTMLUIExclusionsAreCurrent keeps the exclusion lists, htmlUIRoutes
// and scrapeRoutes, honest in the direction the other tests cannot see. A newly
// added route that is missing from them already fails TestOpenAPI_AllRoutesDocumented;
// an entry left behind by a deleted route would silently widen the blind spot,
// so it fails here instead.
func TestOpenAPI_HTMLUIExclusionsAreCurrent(t *testing.T) {
	t.Parallel()

	registered := make(map[string]struct{})
	for _, route := range extractRegisteredRoutes(t) {
		registered[route.String()] = struct{}{}
	}

	for route := range htmlUIRoutes {
		assert.Containsf(t, registered, route,
			"htmlUIRoutes withholds %q from the spec, but no Go source registers it any more", route)
	}
	for route := range scrapeRoutes {
		assert.Containsf(t, registered, route,
			"scrapeRoutes withholds %q from the spec, but no Go source registers it any more", route)
	}
}

// packageFiles parses the non-test Go files of the package in dir.
func packageFiles(t *testing.T, dir string) []*ast.File {
	t.Helper()

	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	require.NoError(t, err)
	fileSet := token.NewFileSet()
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fileSet, path, nil, parser.SkipObjectResolution)
		require.NoErrorf(t, err, "parsing %s", path)
		files = append(files, parsed)
	}
	require.NotEmptyf(t, files, "no Go files in %s", dir)
	return files
}

// structJSONField is one marshalled field of a Go struct: its Go name, and
// its wire name.
type structJSONField struct {
	goName    string
	name      string
	omitEmpty bool
}

// structJSONFields returns, for every named struct in the server package, in
// internal/model, which holds the shared records the API sends and takes
// (TripSummary, APIKey, LocationReport), and in internal/feedhealth, which
// holds GET /api/v1/admin/health's body, the JSON fields it marshals to.
// Fields tagged `json:"-"` are skipped, and an untagged exported field
// marshals under its Go name.
func structJSONFields(t *testing.T) map[string][]structJSONField {
	t.Helper()

	structs := make(map[string][]structJSONField)
	_, files := moduleFiles(t, true)
	files = append(files, packageFiles(t, "../model")...)
	files = append(files, packageFiles(t, "../feedhealth")...)
	files = append(files, packageFiles(t, "../reporting")...)
	files = append(files, packageFiles(t, "../alerting")...)
	files = append(files, packageFiles(t, "../store")...)
	files = append(files, packageFiles(t, "../auth")...)
	files = append(files, packageFiles(t, "../api")...)
	for _, parsed := range files {
		ast.Inspect(parsed, func(node ast.Node) bool {
			spec, ok := node.(*ast.TypeSpec)
			if !ok {
				return true
			}
			definition, ok := spec.Type.(*ast.StructType)
			if !ok {
				return true
			}

			fields := make([]structJSONField, 0, len(definition.Fields.List))
			for _, field := range definition.Fields.List {
				if len(field.Names) == 0 {
					continue // Embedded field; none of the mapped structs use one.
				}
				name, omitEmpty, marshalled := jsonTag(field)
				if !marshalled {
					continue
				}
				fields = append(fields, structJSONField{goName: field.Names[0].Name, name: name, omitEmpty: omitEmpty})
			}
			structs[spec.Name.Name] = fields
			return true
		})
	}

	return structs
}

// jsonTag reads a struct field's encoding/json tag. It reports the wire name,
// whether the field is omitted when empty, and whether it is marshalled at all.
func jsonTag(field *ast.Field) (name string, omitEmpty, marshalled bool) {
	name = field.Names[0].Name
	if field.Tag == nil {
		return name, false, field.Names[0].IsExported()
	}

	value, err := strconv.Unquote(field.Tag.Value)
	if err != nil {
		return name, false, field.Names[0].IsExported()
	}
	tag, ok := reflect.StructTag(value).Lookup("json")
	if !ok {
		return name, false, field.Names[0].IsExported()
	}

	parts := strings.Split(tag, ",")
	if parts[0] == "-" && len(parts) == 1 {
		return "", false, false
	}
	if parts[0] != "" {
		name = parts[0]
	}
	return name, slices.Contains(parts[1:], "omitempty"), true
}

// TestOpenAPI_SchemaPropertiesMatchStructs holds every response schema to the
// Go struct it describes: the property set must match the struct's JSON tags
// exactly, and a field marshalled unconditionally must be listed in `required`.
//
// This is the guard the earlier rounds lacked. Routes and constraints were
// pinned to Go, but schema bodies were not, so `User.active` could be added in
// #92 and go undocumented without anything failing.
func TestOpenAPI_SchemaPropertiesMatchStructs(t *testing.T) {
	t.Parallel()
	spec := apitest.LoadOpenAPISpec(t)
	mappings := spec.Mappings()
	structs := structJSONFields(t)

	for schemaName, structName := range schemaStructs {
		t.Run(schemaName, func(t *testing.T) {
			schema, ok := mappings["#/components/schemas/"+schemaName]
			require.Truef(t, ok, "schema %s must exist", schemaName)

			fields, ok := structs[structName]
			require.Truef(t, ok, "Go struct %s must exist", structName)
			require.NotEmptyf(t, fields, "Go struct %s must marshal at least one field", structName)

			properties, ok := schema["properties"].(map[string]any)
			require.Truef(t, ok, "%s must declare properties", schemaName)

			required := make(map[string]struct{})
			if listed, ok := schema["required"].([]any); ok {
				for _, name := range listed {
					required[name.(string)] = struct{}{}
				}
			}

			documented := make([]string, 0, len(properties))
			for name := range properties {
				documented = append(documented, name)
			}
			marshalled := make([]string, 0, len(fields))
			for _, field := range fields {
				marshalled = append(marshalled, field.name)
			}
			slices.Sort(documented)
			slices.Sort(marshalled)
			assert.Equalf(t, marshalled, documented,
				"%s properties must match the JSON fields %s marshals", schemaName, structName)

			for _, field := range fields {
				_, isRequired := required[field.name]
				if field.omitEmpty {
					assert.Falsef(t, isRequired,
						"%s.%s is omitempty in %s, so it must not be listed as required",
						schemaName, field.name, structName)
					continue
				}
				assert.Truef(t, isRequired,
					"%s.%s is always marshalled by %s, so it must be listed as required",
					schemaName, field.name, structName)
			}
		})
	}
}

// TestOpenAPI_RequestSchemaPropertiesMatchStructs holds each request schema's
// property set to the struct the handler decodes into.
//
// Response schemas were already pinned; request bodies were the remaining gap,
// and it is the one that bites hardest: these schemas all set
// additionalProperties: false, so a field the spec omits is a field a
// spec-following client cannot send.
func TestOpenAPI_RequestSchemaPropertiesMatchStructs(t *testing.T) {
	t.Parallel()
	spec := apitest.LoadOpenAPISpec(t)
	mappings := spec.Mappings()
	structs := structJSONFields(t)

	for schemaName, structName := range requestSchemaStructs {
		t.Run(schemaName, func(t *testing.T) {
			schema, ok := mappings["#/components/schemas/"+schemaName]
			require.Truef(t, ok, "schema %s must exist", schemaName)

			fields, ok := structs[structName]
			require.Truef(t, ok, "Go struct %s must exist", structName)
			require.NotEmptyf(t, fields, "Go struct %s must decode at least one field", structName)

			properties, ok := schema["properties"].(map[string]any)
			require.Truef(t, ok, "%s must declare properties", schemaName)

			documented := make([]string, 0, len(properties))
			for name := range properties {
				documented = append(documented, name)
			}
			decoded := make([]string, 0, len(fields))
			for _, field := range fields {
				decoded = append(decoded, field.name)
			}
			slices.Sort(documented)
			slices.Sort(decoded)

			assert.Equalf(t, decoded, documented,
				"%s properties must match the JSON fields %s decodes; it sets additionalProperties: false, so anything missing here is unsendable",
				schemaName, structName)
		})
	}
}

// TestOpenAPI_RequestSchemasRejectUnknownFields holds every request schema to
// additionalProperties: false. Each handler decodes with DisallowUnknownFields,
// so a schema without it tells clients an extra field is fine when the server
// answers 400. LoginRequest lacked it after login became strict (#936).
func TestOpenAPI_RequestSchemasRejectUnknownFields(t *testing.T) {
	t.Parallel()
	mappings := apitest.LoadOpenAPISpec(t).Mappings()

	for schemaName := range requestSchemaStructs {
		schema, ok := mappings["#/components/schemas/"+schemaName]
		require.Truef(t, ok, "schema %s must exist", schemaName)
		assert.Equalf(t, false, schema["additionalProperties"],
			"%s must set additionalProperties: false, as its handler rejects unknown fields", schemaName)
	}
}

// TestOpenAPI_EveryRequestBodyIsPinned keeps requestSchemaStructs complete.
// The map is maintained by hand, and a request schema left out of it is simply
// never checked — which is how UpdateUserRequest.password went undocumented
// after the request-schema guard already existed. So every schema an operation
// takes as its JSON body must be mapped.
func TestOpenAPI_EveryRequestBodyIsPinned(t *testing.T) {
	t.Parallel()
	spec := apitest.LoadOpenAPISpec(t)

	bodies := 0
	for path, pathItem := range spec.Paths {
		for method, raw := range pathItem {
			if _, isOperation := operationMethods[method]; !isOperation {
				continue
			}
			operation, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			schema := jsonRequestSchema(operation)
			if schema == "" {
				continue
			}
			bodies++
			assert.Containsf(t, requestSchemaStructs, schema,
				"%s %s takes %s as its request body, so requestSchemaStructs must map it to the struct the handler decodes into",
				strings.ToUpper(method), path, schema)
		}
	}

	require.NotZero(t, bodies, "expected operations with JSON request bodies")
}

// jsonRequestSchema returns the component name an operation's JSON request
// body references, or "" when it has none.
func jsonRequestSchema(operation map[string]any) string {
	body, ok := operation["requestBody"].(map[string]any)
	if !ok {
		return ""
	}
	content, ok := body["content"].(map[string]any)
	if !ok {
		return ""
	}
	media, ok := content["application/json"].(map[string]any)
	if !ok {
		return ""
	}
	schema, ok := media["schema"].(map[string]any)
	if !ok {
		return ""
	}
	ref, _ := schema["$ref"].(string)
	return strings.TrimPrefix(ref, "#/components/schemas/")
}

// TestOpenAPI_NoticeChoicesMatchCode holds the effects and causes the spec
// lists for a rider notice to the ones notices.Validate accepts, in the order
// the form offers them.
func TestOpenAPI_NoticeChoicesMatchCode(t *testing.T) {
	t.Parallel()
	mappings := apitest.LoadOpenAPISpec(t).Mappings()
	for schemaName, choices := range map[string][]notices.Choice{"NoticeEffect": notices.Effects, "NoticeCause": notices.Causes} {
		schema, ok := mappings["#/components/schemas/"+schemaName]
		require.Truef(t, ok, "schema %s must exist", schemaName)
		want := make([]any, len(choices))
		for i, c := range choices {
			want[i] = c.Value
		}
		assert.Equal(t, want, schema["enum"], schemaName)
	}
}

// TestOpenAPI_NoticeRequestTakesAnEmptyCause: the API reads an empty cause as
// none given (TestHandleCreateNotice_AnEmptyCauseIsNotGiven), so the
// request's schema takes "" beside the causes, and a client that checks its
// body against the spec can send it.
func TestOpenAPI_NoticeRequestTakesAnEmptyCause(t *testing.T) {
	t.Parallel()
	schema, ok := apitest.LoadOpenAPISpec(t).Mappings()["#/components/schemas/NoticeRequest"]
	require.True(t, ok, "schema NoticeRequest must exist")
	properties, ok := schema["properties"].(map[string]any)
	require.True(t, ok)
	cause, ok := properties["cause"].(map[string]any)
	require.True(t, ok, "NoticeRequest.cause must exist")
	assert.Equal(t, []any{
		map[string]any{"$ref": "#/components/schemas/NoticeCause"},
		map[string]any{"const": ""},
	}, cause["anyOf"])
}

// TestOpenAPI_NoticeLimitsMatchCode holds the lengths the spec gives a rider
// notice's fields to the ones notices.Validate enforces.
func TestOpenAPI_NoticeLimitsMatchCode(t *testing.T) {
	t.Parallel()
	schema, ok := apitest.LoadOpenAPISpec(t).Mappings()["#/components/schemas/NoticeRequest"]
	require.True(t, ok, "schema NoticeRequest must exist")
	properties, ok := schema["properties"].(map[string]any)
	require.True(t, ok)
	for field, want := range map[string]struct {
		key   string
		limit int
	}{
		"header":      {"maxLength", notices.MaxHeaderLength},
		"description": {"maxLength", notices.MaxDescriptionLength},
		"url":         {"maxLength", notices.MaxURLLength},
		"targets":     {"maxItems", notices.MaxTargets},
	} {
		property, ok := properties[field].(map[string]any)
		require.Truef(t, ok, "NoticeRequest.%s must exist", field)
		assert.EqualValuesf(t, want.limit, property[want.key], "NoticeRequest.%s %s", field, want.key)
	}
}
