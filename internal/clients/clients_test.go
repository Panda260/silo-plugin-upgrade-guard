package clients

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// serve answers "METHOD /path?query" (or without the query) from a table.
func serve(t *testing.T, answers map[string]string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, k := range []string{r.URL.RequestURI(), r.URL.Path} {
			if a, ok := answers[k]; ok {
				fmt.Fprint(w, a)
				return
			}
		}
		t.Errorf("unexpected request %s", r.URL.Path+"?"+r.URL.RawQuery)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestSiloMedia(t *testing.T) {
	const q = "/api/v2/admin/catalog/items?content_ids=%s&include_file_paths=true"
	base := serve(t, map[string]string{
		fmt.Sprintf(q, "m"): `{"items":[{"type":"movie","title":"Film","tmdb_id":"603","versions":[{"file_id":"1","file_path":"/a/x.mkv"},{"file_id":"2","file_path":"/mnt/b/y.mkv"}]}]}`,
		fmt.Sprintf(q, "e"): `{"items":[{"type":"episode","title":"Pilot","series_id":"s","series_title":"Show","season_number":1,"episode_number":2,"tvdb_id":"999","versions":[{"file_id":"3","file_path":"/c/z.mkv"}]}]}`,
		fmt.Sprintf(q, "s"): `{"items":[{"type":"series","title":"Show","tvdb_id":"42","versions":[]}]}`,
	})
	s := NewSilo(base+"/", "key")
	for _, tc := range []struct {
		session Session
		want    *Media
	}{
		{Session{FileID: "2", ItemID: "m"}, &Media{Title: "Film", FileName: "y.mkv", TMDBID: "603"}},
		{Session{FileID: "9", ItemID: "m"}, nil},
		{Session{FileID: "3", ItemID: "e"}, &Media{Title: "Show S01E02", FileName: "z.mkv", TVDBID: "42"}},
	} {
		got, err := s.Media(context.Background(), tc.session)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Media(%+v) = %+v, %v; want %+v", tc.session, got, err, tc.want)
		}
	}
}

func TestSiloSessionsReadsEveryPage(t *testing.T) {
	base := serve(t, map[string]string{
		"/api/v2/admin/sessions?":         `{"items":[{"session_id":"a","media_file_id":"1"}],"page":{"has_more":true,"next_cursor":"n"}}`,
		"/api/v2/admin/sessions":          `{"items":[{"session_id":"a","media_file_id":"1"}],"page":{"has_more":true,"next_cursor":"n"}}`,
		"/api/v2/admin/sessions?cursor=n": `{"items":[{"session_id":"b","media_file_id":"2"}],"page":{"has_more":false}}`,
	})
	got, err := NewSilo(base, "k").Sessions(context.Background())
	if err != nil || len(got) != 2 || got[1].FileID != "2" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestArrFind(t *testing.T) {
	ctx := context.Background()
	base := serve(t, map[string]string{
		"/api/v3/movie?tmdbId=603":        `[{"id":7,"movieFile":{"path":"/movies/F/y.mkv"}}]`,
		"/api/v3/movie?tmdbId=604":        `[{"id":8}]`,
		"/api/v3/series?tvdbId=42":        `[{"id":5}]`,
		"/api/v3/episodefile?seriesId=5":  `[{"id":1,"path":"/n/other.mkv"},{"id":2,"path":"/n/z.mkv"}]`,
		"/api/v3/episode?episodeFileId=2": `[{"id":31},{"id":32}]`,
	})
	radarr, sonarr := NewArr(Radarr, base, "k"), NewArr(Sonarr, base, "k")
	for _, tc := range []struct {
		arr   *Arr
		media Media
		want  *Target
	}{
		{radarr, Media{TMDBID: "603", FileName: "y.mkv"}, &Target{Arr: base, MovieID: 7}},
		{radarr, Media{TMDBID: "603", FileName: "uhd.mkv"}, nil},
		{radarr, Media{TMDBID: "604", FileName: "y.mkv"}, nil},
		{radarr, Media{TVDBID: "42", FileName: "z.mkv"}, nil},
		{sonarr, Media{TVDBID: "42", FileName: "z.mkv"}, &Target{Arr: base, Episodes: []int{31, 32}}},
	} {
		got, err := tc.arr.Find(ctx, tc.media)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s Find(%+v) = %+v, %v; want %+v", tc.arr.kind, tc.media, got, err, tc.want)
		}
	}
}

func TestSABnzbd(t *testing.T) {
	ctx := context.Background()
	base := serve(t, map[string]string{
		"/api?apikey=k&mode=queue&nzo_ids=a%2Cb%2Cc&output=json":  `{"queue":{"slots":[{"nzo_id":"a","status":"Paused"},{"nzo_id":"b","status":"Queued"}]}}`,
		"/api?apikey=k&mode=queue&name=pause&output=json&value=b": `{"status":true,"nzo_ids":["b"]}`,
		"/api?apikey=bad&mode=queue&nzo_ids=none&output=json":     `{"status":false,"error":"API Key Incorrect"}`,
	})
	got, err := NewSABnzbd(base, "k").Status(ctx, []string{"a", "b", "c"})
	if err != nil || !reflect.DeepEqual(got, map[string]Status{"a": Paused, "b": Active}) {
		t.Fatalf("got %v, %v", got, err)
	}
	if err := NewSABnzbd(base, "k").Pause(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := NewSABnzbd(base, "bad").Check(ctx); err == nil || !strings.Contains(err.Error(), "API Key Incorrect") {
		t.Fatalf("got %v", err)
	}
}

func TestErrorsNeverShowTheKey(t *testing.T) {
	err := NewSABnzbd("http://127.0.0.1:1", "topsecret").Check(context.Background())
	if err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("got %v", err)
	}
}

func TestQBittorrent(t *testing.T) {
	ctx := context.Background()
	logins, valid := 0, ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			logins++
			if r.FormValue("password") != "right" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			valid = fmt.Sprint("sid", logins)
			http.SetCookie(w, &http.Cookie{Name: "QBT_SID_8080", Value: valid})
			w.WriteHeader(http.StatusNoContent)
			return
		}
		c, err := r.Cookie("QBT_SID_8080")
		if r.Header.Get("Authorization") != "Bearer key" && (err != nil || c.Value != valid) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `[{"hash":"ab","state":"stalledDL"},{"hash":"cd","state":"stoppedDL"},{"hash":"ef","state":"stoppedUP"},{"hash":"01","state":"moving"}]`)
	}))
	t.Cleanup(s.Close)
	want := map[string]Status{"ab": Active, "cd": Paused, "ef": Gone, "01": Unknown}

	q := NewQBittorrent(s.URL, "", "user", "right")
	for range 2 {
		got, err := q.Status(ctx, []string{"ab"})
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, %v", got, err)
		}
		valid = "expired" // the next call has to sign in again
	}
	if logins != 2 {
		t.Fatalf("%d logins, want 2", logins)
	}

	logins = 0
	if err := NewQBittorrent(s.URL, "key", "", "").Check(ctx); err != nil || logins != 0 {
		t.Fatalf("API key: %v, %d logins", err, logins)
	}
	bad := NewQBittorrent(s.URL, "", "user", "wrong")
	for range 3 {
		if err := bad.Check(ctx); err == nil {
			t.Fatal("a wrong password was accepted")
		}
	}
	if logins != 1 {
		t.Fatalf("a wrong password was tried %d times, want once", logins)
	}
}
