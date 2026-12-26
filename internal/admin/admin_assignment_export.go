package admin

import (
	"encoding/csv"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
)

var assignmentCSVHeader = []string{
	"driver_email", "driver_name", "driver_active", "vehicle_id", "vehicle_label", "agency_tag", "vehicle_active",
}

func (ui *AdminUI) assignmentExport(w http.ResponseWriter, r *http.Request) {
	assignments, err := ui.roster.ListAssignmentRoster(r.Context())
	if err != nil {
		slog.Error("vehicle assignments: list roster", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="vehicle-assignments.csv"`)
	w.Header().Set("Cache-Control", "no-store")

	writer := csv.NewWriter(w)
	if err := writer.Write(assignmentCSVHeader); err != nil {
		slog.Error("vehicle assignments: write CSV header", "error", err)
		return
	}
	for _, a := range assignments {
		err := writer.Write([]string{
			httpx.CSVText(a.DriverEmail), httpx.CSVText(a.DriverName), strconv.FormatBool(a.DriverActive),
			httpx.CSVText(a.VehicleID), httpx.CSVText(a.VehicleLabel), httpx.CSVText(a.AgencyTag),
			strconv.FormatBool(a.VehicleActive),
		})
		if err != nil {
			slog.Error("vehicle assignments: write CSV row", "error", err)
			return
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		slog.Error("vehicle assignments: flush CSV", "error", err)
	}
}
