// Command server runs the Vehicle Positions server, or its reset-admin
// subcommand. Everything it does lives in internal/app.
package main

import "github.com/OneBusAway/vehicle-positions/internal/app"

func main() {
	app.Main()
}
