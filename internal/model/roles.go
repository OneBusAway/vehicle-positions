package model

import (
	"net/http"
	"slices"
)

// The role vocabulary. A JWT's "role" claim, a stored user's role column and
// every role check in the server all draw on these four names, so a role
// cannot be spelled one way in one place and another elsewhere.
const (
	RoleDriver = "driver"
	RoleAdmin  = "admin"
	RoleViewer = "viewer"
	RoleRider  = "rider"
)

// staffRoles are the roles a member of staff may hold: the ones the user form
// offers, and the ones the staff API admits. A rider is deliberately not one
// of them — a rider token is signed with the same secret and would otherwise
// validate on staff routes.
var staffRoles = []string{RoleDriver, RoleAdmin, RoleViewer}

// driverAPIRoles are the staff roles the driver API admits: the drivers it is
// for, and admins, as it always has. A viewer can sign in to the admin but
// must not start a trip or report a position, so it is refused at the door.
var driverAPIRoles = []string{RoleDriver, RoleAdmin}

// StaffRoles returns the roles a member of staff may hold (staffRoles). It
// returns a copy, so no caller can change who the staff API admits.
func StaffRoles() []string { return slices.Clone(staffRoles) }

// DriverAPIRoles returns the roles the driver API admits (driverAPIRoles). It
// returns a copy, so no caller can change who the driver API admits.
func DriverAPIRoles() []string { return slices.Clone(driverAPIRoles) }

// AdminGateAllows is the one rule auth.RequireAdmin and requireAdminPage share:
// an admin may do anything, and a viewer may only read. GET and HEAD are the
// only methods an admin route serves without changing anything, so a viewer is
// refused every other method on every admin route, including one added later,
// without the route having to say so.
func AdminGateAllows(role, method string) bool {
	switch role {
	case RoleAdmin:
		return true
	case RoleViewer:
		return method == http.MethodGet || method == http.MethodHead
	}
	return false
}

// ValidUserRole reports whether role is one of the roles the user form offers.
// Anything else (including empty) is rejected server-side even though the
// <select> only ever submits one of these values, since form submissions
// aren't trustworthy.
func ValidUserRole(role string) bool { return slices.Contains(staffRoles, role) }

// ValidUserRoleFilter reports whether role is a usable role *filter* value:
// either empty, meaning "all roles", or a role a user may actually hold. It
// mirrors ValidTripStatus and is shared by the users JSON endpoint and the
// users admin page.
func ValidUserRoleFilter(role string) bool { return role == "" || ValidUserRole(role) }

// AdminUIRole reports whether role may sign in to the admin UI: an admin, or
// a viewer, who may read every page the admin may (AdminGateAllows).
func AdminUIRole(role string) bool { return AdminGateAllows(role, http.MethodGet) }
