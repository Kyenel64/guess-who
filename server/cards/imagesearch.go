package cards

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// BraveImageFinder is the general image-search fallback, using the Brave
// Search image API (https://api.search.brave.com). It is only enabled when
// BRAVE_API_KEY is set.
type BraveImageFinder struct {
	APIKey   string
	Endpoint string // defaults to https://api.search.brave.com/res/v1/images/search
	HTTP     *http.Client
}

func (BraveImageFinder) Name() string { return "image_search" }

type braveResponse struct {
	Results []struct {
		Title     string `json:"title"`
		URL       string `json:"url"` // page the image is on
		Thumbnail struct {
			Src string `json:"src"`
		} `json:"thumbnail"`
		Properties struct {
			URL string `json:"url"`
		} `json:"properties"`
	} `json:"results"`
}

func (f BraveImageFinder) Find(ctx context.Context, c Candidate) (*Image, error) {
	q := c.ImageSearchQuery
	if strings.TrimSpace(q) == "" {
		q = c.Name
	}
	endpoint := f.Endpoint
	if endpoint == "" {
		endpoint = "https://api.search.brave.com/res/v1/images/search"
	}
	v := url.Values{}
	v.Set("q", q)
	v.Set("count", "5")
	v.Set("safesearch", "strict")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+v.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", f.APIKey)
	client := f.HTTP
	if client == nil {
		client = defaultHTTP
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("image search: HTTP %d", resp.StatusCode)
	}
	var out braveResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	for _, r := range out.Results {
		// Brave's own thumbnail host is reliable to hotlink; fall back to
		// the original image.
		u := r.Thumbnail.Src
		if u == "" {
			u = r.Properties.URL
		}
		if strings.HasPrefix(u, "https://") {
			return &Image{URL: u, PageURL: r.URL, Source: "image_search"}, nil
		}
	}
	return nil, nil
}
