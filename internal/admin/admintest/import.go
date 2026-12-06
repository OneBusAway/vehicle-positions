package admintest

import (
	"bytes"
	"context"
	"mime/multipart"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/require"
)

// NoopStore's imports plan and write nothing; the wiring tests never get as
// far as them with a file.
func (n *NoopStore) PlanVehicleImport(_ context.Context, rows []store.VehicleImportRow) ([]store.ImportOutcome, error) {
	return make([]store.ImportOutcome, len(rows)), nil
}

func (n *NoopStore) ImportVehicles(_ context.Context, _ store.ImportPreview, rows []store.VehicleImportRow) ([]store.ImportOutcome, error) {
	return make([]store.ImportOutcome, len(rows)), nil
}

func (n *NoopStore) PlanDriverImport(_ context.Context, rows []store.DriverImportRow) ([]store.ImportOutcome, error) {
	return make([]store.ImportOutcome, len(rows)), nil
}

func (n *NoopStore) ImportDrivers(_ context.Context, _ store.ImportPreview, rows []store.DriverImportRow, _ func() string) ([]store.ImportOutcome, error) {
	return make([]store.ImportOutcome, len(rows)), nil
}

func MultipartFile(t *testing.T, file []byte) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "import.csv")
	require.NoError(t, err)
	_, err = fw.Write(file)
	require.NoError(t, err)
	require.NoError(t, mw.Close())
	return mw.FormDataContentType(), &buf
}
