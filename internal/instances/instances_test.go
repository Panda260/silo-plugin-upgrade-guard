package instances

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/Panda260/silo-plugin-upgrade-guard/internal/guard"
)

type memory struct{ data []byte }

func (m *memory) Read(context.Context, string) ([]byte, error) { return m.data, nil }
func (m *memory) Update(_ context.Context, _ string, change func([]byte) ([]byte, error)) error {
	data, err := change(m.data)
	if err == nil {
		m.data = data
	}
	return err
}

func arr(t *testing.T, app string) string {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "right" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprintf(w, `{"appName":%q}`, app)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func do(t *testing.T, s *Server, method, path, role, body string) (int, string) {
	t.Helper()
	resp, err := s.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: method, Path: path, Body: []byte(body),
		Headers: map[string]string{"X-Silo-User-Role": role, "Content-Type": "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	return int(resp.GetStatusCode()), string(resp.GetBody())
}

func TestAddEditRemove(t *testing.T) {
	store, changes := &memory{}, 0
	s := New(store, func() { changes++ }, nil, nil)
	save := func(id, kind, url, key string) (int, string) {
		body, _ := json.Marshal(map[string]string{"id": id, "kind": kind, "url": url, "api_key": key})
		return do(t, s, "POST", "/api/instances/save", "admin", string(body))
	}
	var urls []string
	for range 8 { // more than any fixed number of slots
		u := arr(t, "Radarr")
		urls = append(urls, u)
		if code, body := save("", "Radarr", u+"/", "right"); code != 200 || strings.Contains(body, "right") {
			t.Fatalf("add: %d %s", code, body)
		}
	}
	list, _ := s.List(context.Background())
	if len(list) != 8 || changes != 8 || list[0].URL != urls[0] {
		t.Fatalf("%d instances, %d changes", len(list), changes)
	}

	for name, in := range map[string][4]string{
		"wrong key":           {"", "Radarr", arr(t, "Radarr"), "wrong"},
		"wrong application":   {"", "Sonarr", arr(t, "Radarr"), "right"},
		"no key":              {"", "Radarr", arr(t, "Radarr"), ""},
		"address used twice":  {"", "Radarr", urls[0], "right"},
		"no scheme":           {"", "Radarr", "radarr.example.com", "right"},
		"unknown type":        {"", "Lidarr", urls[0], "right"},
		"key for new address": {list[0].ID, "Radarr", arr(t, "Radarr"), ""},
		"unknown ID":          {"nope", "Radarr", arr(t, "Radarr"), "right"},
	} {
		if code, body := save(in[0], in[1], in[2], in[3]); code != 422 {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}

	if code, body := save(list[0].ID, "Radarr", urls[0], ""); code != 200 {
		t.Fatalf("edit without a new key: %d %s", code, body)
	}
	if code, _ := do(t, s, "POST", "/api/instances/remove", "admin", `{"id":"`+list[1].ID+`"}`); code != 200 {
		t.Fatal("remove failed")
	}
	list, _ = s.List(context.Background())
	if len(list) != 7 || list[0].Key != "right" || changes != 10 {
		t.Fatalf("%d instances, %d changes", len(list), changes)
	}
}

func TestTestDoesNotSave(t *testing.T) {
	store, changes := &memory{}, 0
	s := New(store, func() { changes++ }, nil, nil)
	u := arr(t, "Sonarr")
	if code, body := do(t, s, "POST", "/api/instances/save", "admin", `{"kind":"Sonarr","url":"`+u+`","api_key":"right"}`); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}
	list, _ := s.List(context.Background())
	before, id := string(store.data), list[0].ID
	for body, want := range map[string]int{
		`{"id":"` + id + `","kind":"Sonarr","url":"` + u + `"}`:                200, // the stored key
		`{"kind":"Sonarr","url":"` + u + `","api_key":"right"}`:                200,
		`{"kind":"Sonarr","url":"` + u + `","api_key":"wrong"}`:                422,
		`{"id":"` + id + `","kind":"Sonarr","url":"` + arr(t, "Sonarr") + `"}`: 422, // never the stored key elsewhere
	} {
		if code, got := do(t, s, "POST", "/api/instances/test", "admin", body); code != want {
			t.Errorf("%s: %d %s", body, code, got)
		}
	}
	if string(store.data) != before || changes != 1 {
		t.Fatal("testing changed the stored instances")
	}
}

func TestHeld(t *testing.T) {
	var held []guard.Held
	s := New(&memory{}, func() {}, func() []guard.Held { return held }, func(_ context.Context, key string) error {
		if key != "usenet:job" {
			return errors.New("no")
		}
		held = nil
		return nil
	})
	if _, body := do(t, s, "GET", "/api/held", "admin", ""); body != `{"held":[]}` {
		t.Fatal(body)
	}
	held = []guard.Held{{Title: "r", Watching: []string{"m"}, Until: time.Now().Add(90 * time.Second)}}
	if _, body := do(t, s, "GET", "/api/held", "admin", ""); !strings.Contains(body, `"seconds":89`) && !strings.Contains(body, `"seconds":90`) {
		t.Fatal(body)
	}
	if code, _ := do(t, s, "POST", "/api/held/resume", "admin", `{"id":"usenet:other"}`); code != 502 {
		t.Fatalf("got %d", code)
	}
	if code, body := do(t, s, "POST", "/api/held/resume", "admin", `{"id":"usenet:job"}`); code != 200 || body != `{"held":[]}` {
		t.Fatalf("%d %s", code, body)
	}
}

func TestOnlyAdministrators(t *testing.T) {
	if code, _ := do(t, New(&memory{}, func() {}, nil, nil), "GET", "/api/instances", "user", ""); code != 403 {
		t.Fatalf("got %d", code)
	}
}

// TestDevServer shows the page in a browser: DEV_ADDR=127.0.0.1:8098 make dev
func TestDevServer(t *testing.T) {
	addr := os.Getenv("DEV_ADDR")
	if addr == "" {
		t.Skip("DEV_ADDR is not set")
	}
	held := []guard.Held{
		{Key: "a", Outcome: guard.Waiting, Title: "Example.Show.S01E02.2160p", Watching: []string{"Example Show S01E02"}, Playing: true},
		{Key: "b", Outcome: guard.Resumed, Title: "Example.Series.S02E03.2160p", Watching: []string{"Example Series S02E03"}, Playing: true},
		{Key: "c", Outcome: guard.Waiting, Title: "Example.Movie.2160p", Watching: []string{"Example Movie"}, Until: time.Now().Add(12 * time.Minute)},
	}
	s := New(&memory{}, func() {}, func() []guard.Held { return held }, func(_ context.Context, key string) error {
		if key == "c" {
			return errors.New("SABnzbd did not answer")
		}
		held = slices.Clone(held)
		for i := range held {
			if held[i].Key == key {
				held[i].Outcome = guard.Resumed
			}
		}
		return nil
	})
	fmt.Println("page: http://"+addr+"/instances", "test instance:", arr(t, "Radarr"), "key: right")
	t.Fatal(http.ListenAndServe(addr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		resp, _ := s.Handle(r.Context(), &pluginv1.HandleHTTPRequest{Method: r.Method, Path: r.URL.Path, Body: body,
			Headers: map[string]string{"X-Silo-User-Role": "admin", "Content-Type": r.Header.Get("Content-Type")}})
		for k, v := range resp.GetHeaders() {
			w.Header().Set(k, v)
		}
		w.WriteHeader(int(resp.GetStatusCode()))
		_, _ = w.Write(resp.GetBody())
	})))
}
