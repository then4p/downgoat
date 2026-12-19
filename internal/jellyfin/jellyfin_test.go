package jellyfin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseLabel(t *testing.T) {
	for raw, want := range map[string]Label{
		"A HARD DAY":          {Name: "A HARD DAY"},
		"ERAGON_SE_D1_F2":     {Name: "ERAGON"},
		"THE_WIRE_S1_D2":      {Name: "THE WIRE", TV: true, Season: 1},
		"Dark.S02E05":         {Name: "Dark", TV: true, Season: 2, Episode: 5},
		"Dune (1984) Blu-ray": {Name: "Dune", Year: 1984},
		"WONDER_WOMAN_1984":   {Name: "WONDER WOMAN 1984", AltName: "WONDER WOMAN", AltYear: 1984},
		"1917":                {Name: "1917"},
		"BLADE_RUNNER_2049":   {Name: "BLADE RUNNER 2049"},
		"Man Called Otto, A":  {Name: "A Man Called Otto"},
		"Wire, The (2002) D1": {Name: "The Wire", Year: 2002},
		"DISTRICT_9":          {Name: "DISTRICT 9"},
		"SCRUBS_STAFFEL_3":    {Name: "SCRUBS", TV: true, Season: 3},
	} {
		if got := ParseLabel(raw); got != want {
			t.Errorf("%s: got %+v, want %+v", raw, got, want)
		}
	}
}

func testClient(t *testing.T, key string) *Client {
	mux := http.NewServeMux()
	mux.HandleFunc("/imdb/", func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/imdb/"), ".json") {
		case "a hard day":
			fmt.Fprint(w, `{"d":[{"id":"tt3697626","l":"A Hard Day","y":2014,"qid":"movie"},{"id":"tt0058182","l":"A Hard Day's Night","y":1964,"qid":"movie"},{"id":"tt16024152","l":"A Hard Day","y":2021,"qid":"movie"},{"id":"tt2831158","l":"A Hard Day","y":2014,"qid":"short"}]}`)
		case "eragon":
			fmt.Fprint(w, `{"d":[{"id":"tt0449010","l":"Eragon","y":2006,"qid":"movie"},{"id":"nm1","l":"Eragon"}]}`)
		case "the wire":
			fmt.Fprint(w, `{"d":[{"id":"tt0306414","l":"The Wire","y":2002,"qid":"tvSeries"},{"id":"tt13624624","l":"The Wire","y":2021,"qid":"movie"}]}`)
		default:
			fmt.Fprint(w, `{"d":[]}`)
		}
	})
	mux.HandleFunc("/omdb/", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("apikey") != "good" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case q.Get("i") == "tt3697626":
			fmt.Fprint(w, `{"Runtime":"111 min","Actors":"Lee Sun-kyun, Cho Jin-woong, Shin Jung-keun"}`)
		case q.Get("i") == "tt16024152":
			fmt.Fprint(w, `{"Runtime":"85 min"}`)
		case q.Get("s") == "A HARD DAY":
			fmt.Fprint(w, `{"Search":[{"Title":"A Hard Day","Year":"2014","imdbID":"tt3697626","Type":"movie"},{"Title":"A Hard Day","Year":"2021","imdbID":"tt16024152","Type":"movie"},{"Title":"A Hard Day","Year":"1990","imdbID":"tt99999999","Type":"movie"}]}`)
		default:
			fmt.Fprint(w, `{"Response":"False","Error":"Movie not found!"}`)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := NewClient(key)
	c.IMDbURL, c.OMDbURL = srv.URL+"/imdb/", srv.URL+"/omdb/"
	return c
}

func TestIdentify(t *testing.T) {
	for _, tc := range []struct {
		key, name string
		sec       int
		wantID    string
		wantTV    bool
	}{
		{"", "ERAGON_SE_D1_F2", 6200, "tt0449010", false},
		{"", "A HARD DAY", 6693, "", false},                 // two films share the name
		{"", "A Hard Day (2014)", 6693, "tt3697626", false}, // year decides
		{"good", "A HARD DAY", 6693, "tt3697626", false},    // runtime decides
		{"bad", "ERAGON", 6200, "tt0449010", false},         // falls back to IMDb
		{"", "UNKNOWN_DISC", 6693, "", false},
		{"", "THE_WIRE_S1_D2", 3600, "", true}, // episode is unknown
		{"", "THE_WIRE_S01E03", 3600, "tt0306414", true},
	} {
		res, err := testClient(t, tc.key).Identify(context.Background(), tc.name, tc.sec)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if res.Match != nil {
			got = res.Match.IMDbID
		}
		if tc.key == "good" && (res.Match == nil || res.Match.Cast != "Lee Sun-kyun, Cho Jin-woong") {
			t.Errorf("cast missing: %+v", res.Match)
		}
		if got != tc.wantID || (res.MediaType == MediaTV) != tc.wantTV {
			t.Errorf("%s (key %q): got %q %+v", tc.name, tc.key, got, res)
		}
		if tc.wantID == "" && res.Message == "" {
			t.Errorf("%s: no explanation for the user", tc.name)
		}
	}
}

func TestDestination(t *testing.T) {
	root := t.TempDir()
	mk := func(p string) {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("Dune (2021)/Dune.mkv")
	mk("The Wire (2002)/Season 1/The Wire S01E01.mkv")
	mk("the last of us/Season 01/x S01E1.mkv")

	for _, tc := range []struct {
		it   Item
		want string // "" = already exists
	}{
		{Item{MediaType: MediaMovie, Title: "Dune", Year: 2021, IMDbID: "tt1160419"}, ""},
		{Item{MediaType: MediaMovie, Title: "Dune", Year: 1984, IMDbID: "tt0087182"}, "Dune (1984) [imdbid-tt0087182]/Dune (1984) [imdbid-tt0087182].mkv"},
		{Item{MediaType: MediaMovie, Title: "Dune: Part Two", Year: 2024}, "Dune - Part Two (2024)/Dune - Part Two (2024).mkv"},
		{Item{MediaType: MediaMovie, Title: "../../etc/x", Year: 2000}, "-..-etc-x (2000)/-..-etc-x (2000).mkv"},
		{Item{MediaType: MediaTV, Title: "The Wire", Year: 2002, IMDbID: "tt0306414", Season: 1, Episode: 1}, ""},
		{Item{MediaType: MediaTV, Title: "The Wire", Year: 2002, IMDbID: "tt0306414", Season: 1, Episode: 11}, "The Wire (2002)/Season 1/The Wire (2002) S01E11.mkv"},
		{Item{MediaType: MediaTV, Title: "The Wire", Year: 2002, Season: 6, Episode: 2}, "The Wire (2002)/Season 06/The Wire (2002) S06E02.mkv"},
		{Item{MediaType: MediaTV, Title: "The Last of Us", Year: 2023, Season: 1, Episode: 2}, "the last of us/Season 01/The Last of Us (2023) S01E02.mkv"},
	} {
		got, err := Destination(root, tc.it, ".mkv")
		if tc.want == "" {
			if !errors.Is(err, ErrExists) {
				t.Errorf("%+v: want ErrExists, got %q %v", tc.it, got, err)
			}
		} else if err != nil || got != filepath.Join(root, tc.want) {
			t.Errorf("%+v: got %q %v", tc.it, got, err)
		}
	}
	if _, err := Destination(filepath.Join(root, "missing"), Item{MediaType: MediaMovie, Title: "X", Year: 2000}, ".mkv"); err == nil {
		t.Error("a missing library folder must be an error")
	}
}

func TestCopyCleansUpAndNeverOverwrites(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src.mkv")
	if err := os.WriteFile(src, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "a", "b", "movie.mkv")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Copy(ctx, src, dest, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "a")); !os.IsNotExist(err) {
		t.Fatal("canceled copy left files behind")
	}
	if err := Copy(context.Background(), src, dest, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "video" {
		t.Fatalf("got %q", b)
	}
	if err := Copy(context.Background(), src, dest, nil); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(dest)); len(entries) != 1 {
		t.Fatal("temporary file left behind")
	}
}

func TestVerifyOMDbKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("apikey") {
		case "valid":
			fmt.Fprint(w, `{"Title":"The Matrix","Response":"True"}`)
		case "quota":
			fmt.Fprint(w, `{"Response":"False","Error":"Request limit reached!"}`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"Response":"False","Error":"Invalid API key!"}`)
		}
	}))
	t.Cleanup(srv.Close)

	newC := func(key string) *Client {
		c := NewClient(key)
		c.OMDbURL = srv.URL + "/"
		return c
	}

	if err := newC("").VerifyOMDbKey(context.Background()); err == nil {
		t.Fatal("expected error for empty key")
	}
	if err := newC("valid").VerifyOMDbKey(context.Background()); err != nil {
		t.Fatalf("expected valid key to succeed, got %v", err)
	}
	if err := newC("bad").VerifyOMDbKey(context.Background()); err == nil || !strings.Contains(err.Error(), "Invalid API key!") {
		t.Fatalf("expected Invalid API key error, got %v", err)
	}
	if err := newC("quota").VerifyOMDbKey(context.Background()); err == nil || !strings.Contains(err.Error(), "Request limit reached!") {
		t.Fatalf("expected quota error, got %v", err)
	}
}
