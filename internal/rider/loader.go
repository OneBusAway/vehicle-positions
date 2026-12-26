package rider

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gtfs "github.com/OneBusAway/go-gtfs"
	"github.com/OneBusAway/go-gtfs/constants"
	gtfscsv "github.com/OneBusAway/go-gtfs/csv"
)

const (
	// fetchTimeout bounds a single static feed download.
	fetchTimeout = 10 * time.Minute
	// maxFeedBytes caps how much of a downloaded feed is read.
	maxFeedBytes = 512 << 20
)

// LoadStatic reads and parses a GTFS static feed. The source is an http(s) URL
// or a local file path. A nil client means http.DefaultClient, which is what a
// local path needs no client at all for.
func LoadStatic(ctx context.Context, source string, client *http.Client) (*gtfs.Static, error) {
	body, err := FetchFeed(ctx, source, client)
	if err != nil {
		return nil, err
	}
	return parseStatic(body, source)
}

// LoadIndex loads a GTFS static feed and indexes it.
func LoadIndex(ctx context.Context, source string, client *http.Client, now time.Time) (*Index, error) {
	body, err := FetchFeed(ctx, source, client)
	if err != nil {
		return nil, err
	}
	return IndexFromBytes(body, source, now)
}

// IndexFromBytes parses and indexes the raw zip of a GTFS static feed, so a
// caller that keeps a copy of the zip can index it without fetching again.
func IndexFromBytes(body []byte, source string, now time.Time) (*Index, error) {
	static, err := parseStatic(body, source)
	if err != nil {
		return nil, err
	}
	ix, err := BuildIndex(static, source, now)
	if err != nil {
		return nil, err
	}
	// A feed with no usable trip would leave drivers an empty picker at
	// startup. On a refresh it is refused like any bad feed, so the previous
	// index stays in force and the cached copy is not overwritten.
	if ix.Stats().Trips == 0 {
		return nil, fmt.Errorf("rider: GTFS from %q has no usable trips (%d in trips.txt)", ShownGTFSSource(source), len(static.Trips))
	}
	return ix, nil
}

// parseStatic parses the raw zip of a feed. The parser gives each agency of
// a feed whose agency.txt has no agency_id column the id "<name>_id". That
// id is not in the feed, so no consumer could match it, and it is taken off
// here, where the feed's own header tells it from an agency whose real id
// happens to be its name with "_id".
func parseStatic(body []byte, source string) (*gtfs.Static, error) {
	static, err := gtfs.ParseStatic(body, gtfs.ParseStaticOptions{})
	if err != nil {
		return nil, fmt.Errorf("rider: parse GTFS from %q: %w", ShownGTFSSource(source), err)
	}
	if !hasAgencyIDColumn(body) {
		for i := range static.Agencies {
			static.Agencies[i].Id = ""
		}
	}
	return static, nil
}

// hasAgencyIDColumn reports whether the feed's agency.txt has an agency_id
// column, read as the parser reads a header. A feed the parser took has an
// agency.txt it could read; were this not to find it, the ids are left as
// they are.
func hasAgencyIDColumn(body []byte) bool {
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return true
	}
	for _, member := range zr.File {
		if member.Name != string(constants.AgencyFile) {
			continue
		}
		rc, err := member.Open()
		if err != nil {
			return true
		}
		file, err := gtfscsv.New(constants.AgencyFile, rc)
		if err != nil {
			return true
		}
		defer file.Close()
		return slices.Contains(file.HeaderContent(), "agency_id")
	}
	return true
}

// FetchFeed returns the raw bytes of the feed at source, an http(s) URL or a
// local file path. A nil client means http.DefaultClient.
func FetchFeed(ctx context.Context, source string, client *http.Client) ([]byte, error) {
	download, err := FetchFeedConditionally(ctx, source, client, FeedValidators{})
	return download.Body, err
}

// FeedValidators identify the latest accepted HTTP representation of a feed.
type FeedValidators struct {
	ETag, LastModified string
}

// FeedDownload is the result of checking the remote feed or loading a local
// file. On NotModified there is no body to parse.
type FeedDownload struct {
	Body        []byte
	Validators  FeedValidators
	NotModified bool
}

// FetchFeedConditionally fetches source with the validators of the last feed
// the caller accepted. Local files are read in full.
func FetchFeedConditionally(ctx context.Context, source string, client *http.Client, accepted FeedValidators) (FeedDownload, error) {
	if !strings.HasPrefix(source, "http://") && !strings.HasPrefix(source, "https://") {
		body, err := os.ReadFile(source)
		if err != nil {
			// Not wrapped whole: the error repeats the path, and a mistyped
			// address is read as one.
			var pathErr *fs.PathError
			if errors.As(err, &pathErr) {
				err = pathErr.Err
			}
			return FeedDownload{}, fmt.Errorf("rider: read GTFS file %q: %w", ShownGTFSSource(source), err)
		}
		return FeedDownload{Body: body}, nil
	}

	if client == nil {
		client = http.DefaultClient
	}

	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return FeedDownload{}, fmt.Errorf("rider: build GTFS request: %w", withoutURL(err))
	}
	if accepted.ETag != "" {
		req.Header.Set("If-None-Match", accepted.ETag)
	}
	if accepted.LastModified != "" {
		req.Header.Set("If-Modified-Since", accepted.LastModified)
	}
	resp, err := client.Do(req)
	if err != nil {
		return FeedDownload{}, fmt.Errorf("rider: fetch GTFS from %q: %w", ShownGTFSSource(source), withoutURL(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified && accepted != (FeedValidators{}) {
		return FeedDownload{NotModified: true}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return FeedDownload{}, fmt.Errorf("rider: fetch GTFS from %q: status %d", ShownGTFSSource(source), resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes))
	if err != nil {
		return FeedDownload{}, fmt.Errorf("rider: read GTFS from %q: %w", ShownGTFSSource(source), err)
	}
	return FeedDownload{
		Body: body,
		Validators: FeedValidators{
			ETag:         resp.Header.Get("ETag"),
			LastModified: resp.Header.Get("Last-Modified"),
		},
	}, nil
}

// Refresher holds the current Index and swaps in reloaded ones. A failed reload
// leaves the previous index in place, and readers keep using whichever index
// they loaded, so trips already in progress stay valid.
type Refresher struct {
	// Serialize the download and publication so a later refresh can use
	// the already accepted validators and an older load cannot win a race.
	refreshing sync.Mutex
	current    atomic.Pointer[Index]
	load       func(ctx context.Context) (*Index, error)
}

// NewRefresher returns a Refresher serving `initial` until the first successful
// reload.
func NewRefresher(initial *Index, load func(ctx context.Context) (*Index, error)) *Refresher {
	r := &Refresher{load: load}
	r.current.Store(initial)
	return r
}

// Current returns the index in force right now.
func (r *Refresher) Current() *Index { return r.current.Load() }

// RefreshNow reloads the index, swapping it in only on success.
func (r *Refresher) RefreshNow(ctx context.Context) error {
	r.refreshing.Lock()
	defer r.refreshing.Unlock()
	next, err := r.load(ctx)
	if err != nil {
		return err
	}
	r.current.Store(next)
	return nil
}

// Start reloads the index every `every` until ctx is done. It blocks, so
// callers run it in a goroutine.
func (r *Refresher) Start(ctx context.Context, every time.Duration) {
	TickUntilDone(ctx, every, func(time.Time) {
		if err := r.RefreshNow(ctx); err != nil {
			slog.Warn("rider: GTFS refresh failed, keeping the previous index", "error", err)
		}
	})
}

// TickUntilDone calls fn with the tick time on every tick of an
// `every`-interval ticker until ctx is done, and not once after. It is the
// shape every rider background loop has — the GTFS refresher, the
// trusted-feed poller, the reaper and the retention sweep — so a change to
// how they tick lands once. `every` must be positive.
func TickUntilDone(ctx context.Context, every time.Duration, fn func(now time.Time)) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			// A call that outlasts the interval leaves a tick waiting, which
			// select picks as readily as a done ctx.
			if ctx.Err() != nil {
				return
			}
			fn(now)
		}
	}
}
