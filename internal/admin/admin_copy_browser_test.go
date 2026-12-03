package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// copyKeys is an API key store that keeps the keys it makes.
type copyKeys struct {
	mu   sync.Mutex
	keys []model.APIKey
}

func (s *copyKeys) CreateAPIKey(_ context.Context, name, keyHash string) (*model.APIKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := model.APIKey{ID: int64(len(s.keys) + 1), Name: name, KeyHash: keyHash, Active: true, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	s.keys = append([]model.APIKey{key}, s.keys...)
	return &key, nil
}

func (s *copyKeys) ListAPIKeysPage(_ context.Context, limit, offset int) ([]model.APIKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := min(offset, len(s.keys))
	return append([]model.APIKey(nil), s.keys[start:min(start+limit, len(s.keys))]...), nil
}

func (s *copyKeys) CountActiveAPIKeys(_ context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.keys), nil
}

func (s *copyKeys) DeactivateAPIKey(_ context.Context, _ int64) error { return nil }

// TestShell_CopyPressedTwice: a Copy button says Copied for a moment and then
// what it said before. People press it twice to be sure; after the second
// press it still has to come back to its own label and icon, and stay there.
func TestShell_CopyPressedTwice(t *testing.T) {
	b := admintest.OpenBrowser(t)
	ui := newTestAdminUI(t)
	ui.apiKeys = &copyKeys{}
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	site := httptest.NewServer(mux)
	defer site.Close()

	b.Open(site, "/admin/api-keys", "")
	b.Eval(`document.querySelector("#name").value = "Trip planner"; document.querySelector('form[action="/admin/api-keys"]').requestSubmit()`, nil)
	b.Until("the new key is shown with its Copy button", `document.querySelector("#new-key [data-copy-from], [data-copy-from]")`)
	// The clipboard is not what is under test: it takes the text at once, as
	// it does on an https site.
	b.Eval(`Object.defineProperty(navigator, "clipboard", { value: { writeText: () => Promise.resolve() } })`, nil)

	var label string
	b.Eval(`document.querySelector("[data-copy-from]").textContent.trim()`, &label)
	// Every text the button shows is noted, with the time since the first
	// press. The second press comes 0.4 s after the first.
	b.Eval(`(async () => {
		const button = document.querySelector("[data-copy-from]");
		window.copyStart = performance.now();
		window.shownByCopy = [];
		new MutationObserver(() => shownByCopy.push(button.textContent.trim())).observe(button, { childList: true, subtree: true, characterData: true });
		button.click();
		await new Promise((done) => setTimeout(done, 400));
		button.click();
	})()`, nil)
	// The second press's 1.5 s ends 1.9 s after the first; the first's would
	// end at 1.5 s. Half a second past both, every timer has run.
	b.Until("both presses' moments are over", `performance.now() - copyStart > 2400`)

	var after struct {
		Shown []string
		Icons int
	}
	b.Eval(`({ Shown: shownByCopy.filter((s, i) => i === 0 || s !== shownByCopy[i - 1]), Icons: document.querySelectorAll("[data-copy-from] svg").length })`, &after)
	assert.Equal(t, []string{"Copied", label}, after.Shown, "it says Copied, then what it said before, and stays")
	var now string
	b.Eval(`document.querySelector("[data-copy-from]").textContent.trim()`, &now)
	assert.Equal(t, label, now)
	assert.Equal(t, 1, after.Icons, "with its icon")
}
