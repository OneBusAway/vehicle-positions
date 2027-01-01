package store_test

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/migrations"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const trimSavedTextMigration = 46

// An upgrade trims the labels, agency tags and names saved before the server
// trimmed them, of every character strings.TrimSpace removes, and leaves the
// other rows alone.
func TestMigration_TrimSavedTextUpAndDown(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	name := fmt.Sprintf("trim_saved_text_migration_%d", time.Now().UnixNano())
	_, err := store.Pool().Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := store.Pool().Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
		assert.NoError(t, err)
	})
	dbURL, err := url.Parse(storetest.TestDatabaseURL(t))
	require.NoError(t, err)
	dbURL.Path = "/" + name

	src, err := iofs.New(migrations.Files, ".")
	require.NoError(t, err)
	m, err := migrate.NewWithSourceInstance("iofs", src, dbURL.String())
	require.NoError(t, err)
	t.Cleanup(func() { m.Close() })
	conn, err := pgx.Connect(ctx, dbURL.String())
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close(context.Background()) })

	require.NoError(t, m.Migrate(trimSavedTextMigration-1))

	var b strings.Builder
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	spaces := b.String()
	saved := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	vehicles := []struct {
		id, label, agencyTag         string
		wantLabel, wantTag, scenario string
		untouched                    bool
	}{
		{id: "both", label: " Bus 1 ", agencyTag: "north ", wantLabel: "Bus 1", wantTag: "north", scenario: "plain spaces"},
		{id: "label", label: "Bus 2\t", agencyTag: "north", wantLabel: "Bus 2", wantTag: "north", scenario: "only the label"},
		{id: "tag", label: "Bus 3", agencyTag: "\u00a0north", wantLabel: "Bus 3", wantTag: "north", scenario: "only the agency tag"},
		{id: "every", label: spaces + "Bus 4" + spaces, agencyTag: spaces + "north" + spaces, wantLabel: "Bus 4", wantTag: "north", scenario: "every space Go trims"},
		{id: "blank", label: spaces, agencyTag: spaces, scenario: "nothing but spaces"},
		{id: "clean", label: "Bus  5", agencyTag: "north  end", wantLabel: "Bus  5", wantTag: "north  end", scenario: "spaces inside stay", untouched: true},
		{id: "empty", scenario: "already empty", untouched: true},
	}
	for _, v := range vehicles {
		_, err := conn.Exec(ctx, `INSERT INTO vehicles (id, label, agency_tag, updated_at) VALUES ($1, $2, $3, $4)`,
			v.id, v.label, v.agencyTag, saved)
		require.NoError(t, err)
	}
	users := []struct {
		email, name, want string
		untouched         bool
	}{
		{email: "asha@x.org", name: " Asha ", want: "Asha"},
		{email: "every@x.org", name: spaces + "Bo Li" + spaces, want: "Bo Li"},
		{email: "blank@x.org", name: spaces, want: "blank@x.org"},
		{email: "empty@x.org", name: "", want: "empty@x.org"},
		{email: "clean@x.org", name: "Ana  Diaz", want: "Ana  Diaz", untouched: true},
	}
	for _, u := range users {
		_, err := conn.Exec(ctx, `INSERT INTO users (name, email, password_hash, updated_at) VALUES ($1, $2, 'hash', $3)`,
			u.name, u.email, saved)
		require.NoError(t, err)
	}

	check := func() {
		t.Helper()
		for _, v := range vehicles {
			var label, tag string
			var updated time.Time
			require.NoError(t, conn.QueryRow(ctx, `SELECT label, agency_tag, updated_at FROM vehicles WHERE id = $1`, v.id).Scan(&label, &tag, &updated))
			assert.Equal(t, v.wantLabel, label, v.scenario)
			assert.Equal(t, v.wantTag, tag, v.scenario)
			assert.Equal(t, v.untouched, updated.Equal(saved), "%s: updated_at moves only on a row that changed", v.scenario)
		}
		for _, u := range users {
			var got string
			var updated time.Time
			require.NoError(t, conn.QueryRow(ctx, `SELECT name, updated_at FROM users WHERE email = $1`, u.email).Scan(&got, &updated))
			assert.Equal(t, u.want, got, u.email)
			assert.Equal(t, u.untouched, updated.Equal(saved), "%s: updated_at moves only on a row that changed", u.email)
		}
	}
	require.NoError(t, m.Migrate(trimSavedTextMigration))
	check()

	require.NoError(t, m.Migrate(trimSavedTextMigration-1))
	check()
	require.NoError(t, m.Migrate(trimSavedTextMigration), "up applies again after down")
	check()
}
