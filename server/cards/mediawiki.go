package cards

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// UserAgent identifies the server to Wikimedia and Fandom, which ask API
// clients to send one.
const UserAgent = "GuessWhoOnline/0.1 (private party game; MediaWiki API client)"

var defaultHTTP = &http.Client{Timeout: 12 * time.Second}

// mediaWiki queries any MediaWiki API (Wikipedia, Fandom) for a page's
// lead image.
type mediaWiki struct {
	http *http.Client
}

type mwResponse struct {
	Query struct {
		Pages []mwPage `json:"pages"`
	} `json:"query"`
}

type mwPage struct {
	Title     string `json:"title"`
	Index     int    `json:"index"`
	Missing   bool   `json:"missing"`
	FullURL   string `json:"fullurl"`
	Thumbnail *struct {
		Source string `json:"source"`
		Width  int    `json:"width"`
	} `json:"thumbnail"`
	PageProps map[string]string `json:"pageprops"`
	ImageInfo []struct {
		URL      string `json:"url"`
		ThumbURL string `json:"thumburl"`
		Width    int    `json:"width"`
		Height   int    `json:"height"`
		Mime     string `json:"mime"`
	} `json:"imageinfo"`
}

func (p mwPage) disambiguation() bool {
	_, ok := p.PageProps["disambiguation"]
	return ok
}

func (m mediaWiki) client() *http.Client {
	if m.http != nil {
		return m.http
	}
	return defaultHTTP
}

func (m mediaWiki) get(ctx context.Context, api string, params url.Values) (*mwResponse, error) {
	params.Set("format", "json")
	params.Set("formatversion", "2")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := m.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", api, resp.StatusCode)
	}
	var out mwResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

func pageImageParams() url.Values {
	v := url.Values{}
	v.Set("action", "query")
	v.Set("redirects", "1")
	v.Set("prop", "pageimages|info|pageprops")
	v.Set("piprop", "thumbnail")
	v.Set("pithumbsize", "640")
	v.Set("inprop", "url")
	v.Set("ppprop", "disambiguation")
	return v
}

// lookupExact fetches the lead image of the page titled exactly title.
func (m mediaWiki) lookupExact(ctx context.Context, api, title string) (*mwPage, error) {
	v := pageImageParams()
	v.Set("titles", title)
	r, err := m.get(ctx, api, v)
	if err != nil {
		return nil, err
	}
	for _, p := range r.Query.Pages {
		if !p.Missing && !p.disambiguation() {
			p := p
			return &p, nil
		}
	}
	return nil, nil
}

// search runs a full-text search and returns the best few pages, in rank
// order, skipping disambiguation pages.
func (m mediaWiki) search(ctx context.Context, api, query string) ([]mwPage, error) {
	v := pageImageParams()
	v.Set("generator", "search")
	v.Set("gsrsearch", query)
	v.Set("gsrlimit", "3")
	r, err := m.get(ctx, api, v)
	if err != nil {
		return nil, err
	}
	pages := make([]mwPage, 0, len(r.Query.Pages))
	for _, p := range r.Query.Pages {
		if !p.Missing && !p.disambiguation() {
			pages = append(pages, p)
		}
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i].Index < pages[j].Index })
	return pages, nil
}

var iconish = regexp.MustCompile(`(?i)(icon|logo|flag|symbol|sprite|button|favicon|placeholder|wiki[-_ ]?wordmark|site[-_ ]?logo)`)

// largestFileImage is the fallback for wikis whose pages have no page image:
// it lists the files used on the page and picks the largest raster picture.
func (m mediaWiki) largestFileImage(ctx context.Context, api, title string) (string, error) {
	v := url.Values{}
	v.Set("action", "query")
	v.Set("generator", "images")
	v.Set("titles", title)
	v.Set("gimlimit", "20")
	v.Set("prop", "imageinfo")
	v.Set("iiprop", "url|size|mime")
	v.Set("iiurlwidth", "640")
	r, err := m.get(ctx, api, v)
	if err != nil {
		return "", err
	}
	best, bestArea := "", 0
	for _, p := range r.Query.Pages {
		if len(p.ImageInfo) == 0 || iconish.MatchString(p.Title) {
			continue
		}
		ii := p.ImageInfo[0]
		if !strings.HasPrefix(ii.Mime, "image/") || ii.Mime == "image/svg+xml" || ii.Width < 150 || ii.Height < 150 {
			continue
		}
		if area := ii.Width * ii.Height; area > bestArea {
			best, bestArea = ii.ThumbURL, area
			if best == "" {
				best = ii.URL
			}
		}
	}
	return best, nil
}

// WikipediaFinder uses prop=pageimages on Wikipedia.
type WikipediaFinder struct {
	API  string // defaults to https://en.wikipedia.org/w/api.php
	HTTP *http.Client
}

func (WikipediaFinder) Name() string { return "wikipedia" }

func (f WikipediaFinder) Find(ctx context.Context, c Candidate) (*Image, error) {
	api := f.API
	if api == "" {
		api = "https://en.wikipedia.org/w/api.php"
	}
	mw := mediaWiki{http: f.HTTP}
	var firstErr error
	// The exact title is the most precise; the LLM's search query helps
	// with ambiguous names ("Mercury" -> "Mercury planet").
	if p, err := mw.lookupExact(ctx, api, c.Name); err != nil {
		firstErr = err
	} else if p != nil && p.Thumbnail != nil {
		return &Image{URL: p.Thumbnail.Source, PageURL: p.FullURL, Source: "wikipedia"}, nil
	}
	for _, q := range uniqueStrings(c.ImageSearchQuery, c.Name) {
		pages, err := mw.search(ctx, api, q)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, p := range pages {
			if p.Thumbnail != nil {
				return &Image{URL: p.Thumbnail.Source, PageURL: p.FullURL, Source: "wikipedia"}, nil
			}
		}
	}
	return nil, firstErr
}

var fandomSubdomain = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// FandomFinder uses the same MediaWiki API on <wiki>.fandom.com, for
// candidates the LLM tagged with a Fandom wiki (game items, characters).
type FandomFinder struct {
	// APIFor builds the API URL for a wiki; defaults to
	// https://<wiki>.fandom.com/api.php.
	APIFor func(wiki string) string
	HTTP   *http.Client
}

func (FandomFinder) Name() string { return "fandom" }

func (f FandomFinder) Find(ctx context.Context, c Candidate) (*Image, error) {
	wiki := strings.ToLower(strings.TrimSpace(c.FandomWiki))
	// Only a bare subdomain is allowed, so the LLM can't point the server
	// at an arbitrary host.
	if !fandomSubdomain.MatchString(wiki) {
		return nil, nil
	}
	api := "https://" + wiki + ".fandom.com/api.php"
	if f.APIFor != nil {
		api = f.APIFor(wiki)
	}
	mw := mediaWiki{http: f.HTTP}
	var pages []mwPage
	p, err := mw.lookupExact(ctx, api, c.Name)
	if err != nil {
		return nil, err
	}
	if p != nil {
		pages = append(pages, *p)
	} else {
		found, err := mw.search(ctx, api, c.Name)
		if err != nil {
			return nil, err
		}
		pages = found
	}
	for _, p := range pages {
		if p.Thumbnail != nil {
			return &Image{URL: p.Thumbnail.Source, PageURL: p.FullURL, Source: "fandom"}, nil
		}
		u, err := mw.largestFileImage(ctx, api, p.Title)
		if err != nil {
			return nil, err
		}
		if u != "" {
			return &Image{URL: u, PageURL: p.FullURL, Source: "fandom"}, nil
		}
	}
	return nil, nil
}

func uniqueStrings(ss ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range ss {
		s = strings.TrimSpace(s)
		if s == "" || seen[strings.ToLower(s)] {
			continue
		}
		seen[strings.ToLower(s)] = true
		out = append(out, s)
	}
	return out
}
