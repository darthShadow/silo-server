package dialoguelab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The lab reads Wikidata and Wikiquote and nothing else on the internet,
// apart from the chat provider. Wikimedia asks clients to name themselves with
// a contact URL (the public repository) and to go one request at a time.

const (
	// WikimediaUserAgent names the lab and the public repository, and no
	// person or host. A client with no contact falls to 10 requests a minute.
	WikimediaUserAgent = "SiloLab/0 (+https://github.com/Silo-Server/silo-server)"

	hostWikidata  = "www.wikidata.org"
	hostWikiquote = "en.wikiquote.org"
	schemeHTTPS   = "https"
	paramAction   = "action"

	// wikimediaGap is the pause between two requests.
	wikimediaGap = time.Second
	// wikimediaMaxLag is the maxlag parameter: how many seconds of database
	// replication lag a request tolerates before the server refuses it.
	wikimediaMaxLag = "5"
	// wikimediaMaxBody bounds one answer; the longest page read is about 100 KB.
	wikimediaMaxBody = 8 << 20
	// wikimediaMaxWait bounds how long a Retry-After is honored.
	wikimediaMaxWait = 20 * time.Second
	// wikimediaDefaultWait is the pause when an answer asks to retry but names
	// no time.
	wikimediaDefaultWait = 5 * time.Second
)

// ErrPageMissing means Wikiquote has no page with that title.
var ErrPageMissing = errors.New("dialoguelab: wikiquote page does not exist")

// Wikimedia is the lab's client for the two hosts it may reach. It spaces its
// requests one second apart, whoever asks, and honors one Retry-After.
type Wikimedia struct {
	http *http.Client

	mu   sync.Mutex
	next time.Time
}

func allowedHost(host string) bool { return host == hostWikidata || host == hostWikiquote }

// NewWikimedia returns a client that refuses any other host, redirects
// included.
func NewWikimedia() *Wikimedia {
	return &Wikimedia{http: &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 || req.URL.Scheme != schemeHTTPS || !allowedHost(req.URL.Host) {
				return fmt.Errorf("wikimedia: refusing to follow a redirect to %s", req.URL.Host)
			}
			return nil
		},
	}}
}

// wait takes the next request slot and sleeps until it comes.
func (w *Wikimedia) wait(ctx context.Context) error {
	w.mu.Lock()
	at := w.next
	if now := time.Now(); at.Before(now) {
		at = now
	}
	w.next = at.Add(wikimediaGap)
	w.mu.Unlock()
	return sleepContext(ctx, time.Until(at))
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// retryAfter reads a Retry-After header in seconds, bounded.
func retryAfter(h http.Header) time.Duration {
	secs, err := strconv.Atoi(h.Get("Retry-After"))
	if err != nil || secs <= 0 {
		return wikimediaDefaultWait
	}
	return min(time.Duration(secs)*time.Second, wikimediaMaxWait)
}

// get reads one URL. A 429 or 503, or a maxlag refusal inside a 200, waits
// out its Retry-After and tries once more; a second refusal is an error.
func (w *Wikimedia) get(ctx context.Context, u url.URL) ([]byte, error) {
	if u.Scheme != schemeHTTPS || !allowedHost(u.Host) {
		return nil, fmt.Errorf("wikimedia: %s is not an allowed host", u.Host)
	}
	for attempt := 0; ; attempt++ {
		if err := w.wait(ctx); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("wikimedia: build the request: %w", err)
		}
		req.Header.Set("User-Agent", WikimediaUserAgent)
		resp, err := w.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("wikimedia: get %s: %w", u.Host, err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, wikimediaMaxBody))
		_ = resp.Body.Close() // the body is read; a failed close changes nothing
		if readErr != nil {
			return nil, fmt.Errorf("wikimedia: read %s: %w", u.Host, readErr)
		}
		refused := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable ||
			(resp.StatusCode == http.StatusOK && len(body) < 2048 && bytes.Contains(body, []byte(`"code":"maxlag"`)))
		switch {
		case refused && attempt == 0:
			if err := sleepContext(ctx, retryAfter(resp.Header)); err != nil {
				return nil, err
			}
		case refused:
			return nil, fmt.Errorf("wikimedia: %s refused twice (status %d)", u.Host, resp.StatusCode)
		case resp.StatusCode == http.StatusNotFound:
			return nil, ErrPageMissing
		case resp.StatusCode != http.StatusOK:
			return nil, fmt.Errorf("wikimedia: %s answered %d", u.Host, resp.StatusCode)
		default:
			return body, nil
		}
	}
}

// QuoteIDs are the identifiers a title carries in the catalog.
type QuoteIDs struct {
	IMDb, TMDB, TVDB string
	// Series is true for a series and false for a movie.
	Series bool
}

// idPattern is what a catalog identifier looks like. A value that does not
// match never reaches a search query.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// itemPattern is a Wikidata item ID.
var itemPattern = regexp.MustCompile(`^Q[0-9]+$`)

// wikidataLookups lists the Wikidata properties to try, best first: the IMDb
// ID, then TMDB's (movie or series property), then TheTVDB's series ID.
func (ids QuoteIDs) wikidataLookups() [][2]string {
	var out [][2]string
	add := func(property, value string) {
		if idPattern.MatchString(value) {
			out = append(out, [2]string{property, value})
		}
	}
	add("P345", ids.IMDb)
	if ids.Series {
		add("P4983", ids.TMDB)
		add("P4835", ids.TVDB)
	} else {
		add("P4947", ids.TMDB)
	}
	return out
}

func wikidataURL(query url.Values) url.URL {
	query.Set("format", "json")
	query.Set("maxlag", wikimediaMaxLag)
	return url.URL{Scheme: schemeHTTPS, Host: hostWikidata, Path: "/w/api.php", RawQuery: query.Encode()}
}

// QuotePage returns the title of the English Wikiquote page of the work the
// IDs name, or "" when Wikidata knows of none. It costs one search per ID and
// one entity read.
func (w *Wikimedia) QuotePage(ctx context.Context, ids QuoteIDs) (string, error) {
	for _, lookup := range ids.wikidataLookups() {
		body, err := w.get(ctx, wikidataURL(url.Values{
			paramAction: {"query"}, "list": {"search"},
			"srsearch": {"haswbstatement:" + lookup[0] + "=" + lookup[1]},
		}))
		if err != nil {
			return "", err
		}
		var found struct {
			Query struct {
				Search []struct {
					Title string `json:"title"`
				} `json:"search"`
			} `json:"query"`
		}
		if err := json.Unmarshal(body, &found); err != nil {
			return "", fmt.Errorf("wikidata: read the search: %w", err)
		}
		for _, hit := range found.Query.Search[:min(len(found.Query.Search), 3)] {
			title, err := w.sitelink(ctx, hit.Title)
			if err != nil {
				return "", err
			}
			if title != "" {
				return title, nil
			}
		}
	}
	return "", nil
}

// sitelink returns the English Wikiquote title of a Wikidata item, or "".
func (w *Wikimedia) sitelink(ctx context.Context, item string) (string, error) {
	if !itemPattern.MatchString(item) {
		return "", nil
	}
	body, err := w.get(ctx, wikidataURL(url.Values{
		paramAction: {"wbgetentities"}, "ids": {item}, "props": {"sitelinks"}, "sitefilter": {"enwikiquote"},
	}))
	if err != nil {
		return "", err
	}
	var entities struct {
		Entities map[string]struct {
			Sitelinks map[string]struct {
				Title string `json:"title"`
			} `json:"sitelinks"`
		} `json:"entities"`
	}
	if err := json.Unmarshal(body, &entities); err != nil {
		return "", fmt.Errorf("wikidata: read the item: %w", err)
	}
	return entities.Entities[item].Sitelinks["enwikiquote"].Title, nil
}

// QuoteURL is the address of a Wikiquote page.
func QuoteURL(title string) string {
	u := url.URL{Scheme: schemeHTTPS, Host: hostWikiquote, Path: "/wiki/" + strings.ReplaceAll(title, " ", "_")}
	return u.String()
}

// Raw reads the wikitext of a Wikiquote page. A page that does not exist
// answers ErrPageMissing.
func (w *Wikimedia) Raw(ctx context.Context, title string) (string, error) {
	body, err := w.get(ctx, url.URL{
		Scheme: schemeHTTPS, Host: hostWikiquote, Path: "/w/index.php",
		RawQuery: url.Values{"title": {title}, paramAction: {"raw"}, "maxlag": {wikimediaMaxLag}}.Encode(),
	})
	if err != nil {
		return "", err
	}
	return string(body), nil
}
