// Package jellyfin identifies ripped discs and copies them into a Jellyfin library.
package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	MediaMovie = "movie"
	MediaTV    = "tv"

	maxCandidates = 6
)

// Match is one movie or show returned by an online lookup.
type Match struct {
	IMDbID     string `json:"imdb_id,omitempty"`
	Title      string `json:"title"`
	Year       int    `json:"year,omitempty"`
	MediaType  string `json:"media_type"`
	RuntimeMin int    `json:"runtime_min,omitempty"`
	Cast       string `json:"cast,omitempty"`
}

// Result is the outcome of identifying a disc. Match is set only when exactly one
// title fits; otherwise Candidates holds suggestions for a manual choice.
type Result struct {
	Match      *Match
	Candidates []Match
	MediaType  string
	Title      string
	Year       int
	Season     int
	Episode    int
	Message    string
}

// Label holds what can be read from a disc label or movie name.
type Label struct {
	Name    string
	Year    int    // explicit "(1999)"
	AltName string // name without a bare trailing year, which may be part of the title
	AltYear int
	TV      bool
	Season  int
	Episode int
}

var (
	reParenYear = regexp.MustCompile(`[(\[]((?:19|20)\d{2})[)\]]`)
	reTailYear  = regexp.MustCompile(`^(.+?)\s+((?:19|20)\d{2})$`)
	reEpisode   = regexp.MustCompile(`(?i)\bS(\d{1,2})\s?E(\d{1,3})\b`)
	reSeason    = regexp.MustCompile(`(?i)\b(?:S|Season\s?|Staffel\s?|Series\s?)(\d{1,2})\b`)
	reTailJunk  = regexp.MustCompile(`(?i)\s+(?:(?:disc|disk|dvd|bd|cd|d|f)\s?\d{1,2}|blu ?ray|blu-ray|bluray|dvd|bd|uhd|4k|ws|16x9|pal|ntsc|se)$`)
	reArticle   = regexp.MustCompile(`(?i)^(.+), (the|a|an|der|die|das|ein|eine)$`)
	reSpaces    = regexp.MustCompile(`\s+`)
)

// ParseLabel turns a disc label such as "THE_WIRE_S1_D2" into a searchable name.
func ParseLabel(raw string) Label {
	var l Label
	s := tidy(strings.NewReplacer("_", " ", ".", " ").Replace(raw))

	if m := reParenYear.FindStringSubmatchIndex(s); m != nil && tidy(s[:m[0]]) != "" {
		l.Year, _ = strconv.Atoi(s[m[2]:m[3]])
		s = tidy(s[:m[0]] + " " + s[m[1]:])
	}
	if m := reEpisode.FindStringSubmatchIndex(s); m != nil && tidy(s[:m[0]]) != "" {
		l.TV = true
		l.Season, _ = strconv.Atoi(s[m[2]:m[3]])
		l.Episode, _ = strconv.Atoi(s[m[4]:m[5]])
		s = tidy(s[:m[0]])
	} else if m := reSeason.FindStringSubmatchIndex(s); m != nil && tidy(s[:m[0]]) != "" {
		l.TV = true
		l.Season, _ = strconv.Atoi(s[m[2]:m[3]])
		s = tidy(s[:m[0]])
	}
	for {
		next := tidy(reTailJunk.ReplaceAllString(s, ""))
		if next == s || next == "" {
			break
		}
		s = next
	}
	s = reArticle.ReplaceAllString(s, "$2 $1") // "Wire, The" is sorted by its main word
	l.Name = s
	if l.Year == 0 {
		if m := reTailYear.FindStringSubmatch(s); m != nil {
			if y, _ := strconv.Atoi(m[2]); y <= time.Now().Year()+1 {
				l.AltName, l.AltYear = strings.TrimRight(m[1], " -"), y
			}
		}
	}
	return l
}

func tidy(s string) string {
	return strings.Trim(reSpaces.ReplaceAllString(s, " "), " -")
}

var foldReplacer = strings.NewReplacer(
	"&", " and ", "'", "", "’", "", "`", "",
	"ä", "a", "à", "a", "á", "a", "â", "a", "ã", "a", "å", "a",
	"ö", "o", "ò", "o", "ó", "o", "ô", "o", "õ", "o", "ø", "o",
	"ü", "u", "ù", "u", "ú", "u", "û", "u",
	"è", "e", "é", "e", "ê", "e", "ë", "e",
	"ì", "i", "í", "i", "î", "i", "ï", "i",
	"ç", "c", "ñ", "n", "ß", "ss", "æ", "ae", "œ", "oe",
)

// normalize reduces a title to lowercase words for comparison.
func normalize(s string) string {
	s = foldReplacer.Replace(strings.ToLower(s))
	s = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return ' '
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// Client queries OMDb (when a key is set) and IMDb's public title suggestions.
type Client struct {
	HTTP    *http.Client
	OMDbURL string
	IMDbURL string
	OMDbKey string
}

// NewClient returns a client using the public endpoints.
func NewClient(omdbKey string) *Client {
	return &Client{
		HTTP:    &http.Client{Timeout: 15 * time.Second},
		OMDbURL: "https://www.omdbapi.com/",
		IMDbURL: "https://v2.sg.media-imdb.com/suggestion/x/",
		OMDbKey: strings.TrimSpace(omdbKey),
	}
}

// VerifyOMDbKey checks whether the configured OMDb API key is accepted by OMDb.
func (c *Client) VerifyOMDbKey(ctx context.Context) error {
	if strings.TrimSpace(c.OMDbKey) == "" {
		return errors.New("OMDb API key is empty")
	}
	u := c.OMDbURL + "?" + url.Values{"apikey": {c.OMDbKey}, "i": {"tt0133093"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return errors.New("invalid request")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return ue.Err
		}
		return err
	}
	defer resp.Body.Close()

	var body struct {
		Response string `json:"Response"`
		Error    string `json:"Error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body)
	if resp.StatusCode != http.StatusOK {
		if msg := strings.TrimSpace(body.Error); msg != "" {
			return errors.New(msg)
		}
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if strings.EqualFold(body.Response, "True") {
		return nil
	}
	if msg := strings.TrimSpace(body.Error); msg != "" {
		return errors.New(msg)
	}
	return errors.New("unexpected response from OMDb")
}

// Identify looks up a disc name. It returns a Match only if it is unambiguous.
// runtimeSec is the length of the ripped title (0 = unknown).
func (c *Client) Identify(ctx context.Context, name string, runtimeSec int) (Result, error) {
	l := ParseLabel(name)
	res := Result{MediaType: MediaMovie, Title: l.Name, Year: l.Year, Season: l.Season, Episode: l.Episode}
	if l.TV {
		res.MediaType = MediaTV
	}
	if normalize(l.Name) == "" {
		res.Message = "The disc has no usable name"
		return res, nil
	}

	exact, all, err := c.find(ctx, l.Name, l.Year, res.MediaType)
	if err != nil {
		return res, err
	}
	if len(exact) == 0 && l.AltName != "" {
		altExact, altAll, err := c.find(ctx, l.AltName, l.AltYear, res.MediaType)
		if err != nil {
			return res, err
		}
		if len(altAll) > 0 {
			exact, all = altExact, append(altAll, all...)
			res.Title, res.Year = l.AltName, l.AltYear
		}
	}
	res.Candidates = rank(exact, all)

	// Runtimes are comparable only for movies; a TV title may be any episode.
	if runtimeSec > 0 && !l.TV {
		minutes := float64(runtimeSec) / 60
		var fits, unknown []Match
		for _, m := range exact {
			if m.RuntimeMin == 0 {
				unknown = append(unknown, m)
			} else if math.Abs(minutes-float64(m.RuntimeMin)) <= math.Max(8, 0.07*float64(m.RuntimeMin)) {
				fits = append(fits, m)
			}
		}
		if len(fits) == 0 {
			fits = unknown // a matching runtime beats an unlisted one
		}
		if len(exact) == 1 && len(fits) == 0 {
			res.Message = fmt.Sprintf("Found %s (%d), but it runs %d min and the rip is %.0f min", exact[0].Title, exact[0].Year, exact[0].RuntimeMin, minutes)
			return res, nil
		}
		if len(fits) > 0 {
			exact = fits
		}
	}

	switch {
	case len(exact) == 0:
		res.Message = fmt.Sprintf("No exact match found for %q", l.Name)
	case len(exact) > 1:
		res.Message = fmt.Sprintf("%d titles are called %q", len(exact), exact[0].Title)
	case exact[0].Year == 0:
		res.Title = exact[0].Title
		res.Message = "The match has no release year"
	default:
		m := exact[0]
		res.Title, res.Year = m.Title, m.Year
		if l.TV && l.Episode == 0 {
			res.Message = "TV show found. Enter the season and episode of this title"
			return res, nil
		}
		res.Match = &m
	}
	return res, nil
}

// find returns the exact title matches of the wanted type, plus every result.
func (c *Client) find(ctx context.Context, name string, year int, mediaType string) (exact, all []Match, err error) {
	pick := func(all []Match) (out []Match) {
		for _, m := range all {
			if m.MediaType == mediaType && normalize(m.Title) == normalize(name) && (year == 0 || m.Year == year) {
				out = append(out, m)
			}
		}
		return out
	}

	if c.OMDbKey != "" {
		// On any OMDb problem (bad key, quota, outage) fall through to IMDb.
		if all, err := c.searchOMDb(ctx, name); err == nil {
			if exact := pick(all); len(exact) > 0 {
				for i := range exact {
					exact[i].RuntimeMin, exact[i].Cast = c.omdbDetails(ctx, exact[i].IMDbID)
				}
				return exact, all, nil
			}
		}
	}
	all, err = c.searchIMDb(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	return pick(all), all, nil
}

func rank(exact, all []Match) []Match {
	var out []Match
	seen := map[string]bool{}
	for _, m := range append(append([]Match{}, exact...), all...) {
		if seen[m.IMDbID] || len(out) >= maxCandidates {
			continue
		}
		seen[m.IMDbID] = true
		out = append(out, m)
	}
	return out
}

func (c *Client) searchOMDb(ctx context.Context, name string) ([]Match, error) {
	var body struct {
		Search []struct {
			Title  string `json:"Title"`
			Year   string `json:"Year"`
			IMDbID string `json:"imdbID"`
			Type   string `json:"Type"`
		} `json:"Search"`
	}
	if err := c.getJSON(ctx, c.OMDbURL+"?"+url.Values{"apikey": {c.OMDbKey}, "s": {name}}.Encode(), &body); err != nil {
		return nil, fmt.Errorf("OMDb lookup: %w", err)
	}
	var out []Match
	for _, r := range body.Search {
		m := Match{IMDbID: cleanID(r.IMDbID), Title: r.Title, MediaType: MediaMovie}
		switch r.Type {
		case "movie":
		case "series":
			m.MediaType = MediaTV
		default:
			continue
		}
		if len(r.Year) >= 4 { // series look like "2008–2013"
			m.Year, _ = strconv.Atoi(r.Year[:4])
		}
		out = append(out, m)
	}
	return out, nil
}

func (c *Client) omdbDetails(ctx context.Context, id string) (runtimeMin int, cast string) {
	var body struct {
		Runtime string `json:"Runtime"` // "111 min" or "N/A"
		Actors  string `json:"Actors"`
	}
	if id == "" || c.getJSON(ctx, c.OMDbURL+"?"+url.Values{"apikey": {c.OMDbKey}, "i": {id}}.Encode(), &body) != nil {
		return 0, ""
	}
	runtimeMin, _ = strconv.Atoi(strings.TrimSuffix(body.Runtime, " min"))
	if body.Actors != "N/A" {
		cast = strings.Join(firstN(strings.Split(body.Actors, ", "), 2), ", ")
	}
	return runtimeMin, cast
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (c *Client) searchIMDb(ctx context.Context, name string) ([]Match, error) {
	var body struct {
		D []struct {
			ID    string `json:"id"`
			Title string `json:"l"`
			Year  int    `json:"y"`
			Type  string `json:"qid"`
			Cast  string `json:"s"`
		} `json:"d"`
	}
	if err := c.getJSON(ctx, c.IMDbURL+url.PathEscape(strings.ToLower(name))+".json", &body); err != nil {
		return nil, fmt.Errorf("IMDb lookup: %w", err)
	}
	var out []Match
	for _, r := range body.D {
		m := Match{IMDbID: cleanID(r.ID), Title: r.Title, Year: r.Year, Cast: r.Cast}
		switch r.Type {
		case "movie", "tvMovie", "video":
			m.MediaType = MediaMovie
		case "tvSeries", "tvMiniSeries":
			m.MediaType = MediaTV
		default:
			continue // people, shorts, games
		}
		out = append(out, m)
	}
	return out, nil
}

func (c *Client) getJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return errors.New("invalid request")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		// url.Error prints the URL, which contains the API key.
		var ue *url.Error
		if errors.As(err, &ue) {
			return ue.Err
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(v)
}

var reIMDbID = regexp.MustCompile(`^tt\d{5,12}$`)

func cleanID(id string) string {
	if reIMDbID.MatchString(id) {
		return id
	}
	return ""
}
