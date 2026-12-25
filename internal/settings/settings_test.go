package settings

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestCheckReportsMissingInstances(t *testing.T) {
	silo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"items":[]}`))
	}))
	defer silo.Close()
	value, err := structpb.NewStruct(map[string]any{"silo_api_key": "k"})
	if err != nil {
		t.Fatal(err)
	}
	req := &pluginv1.TestConfigurationRequest{Config: []*pluginv1.ConfigEntry{{Key: "general", Value: value}}}
	for n, wantOK := range []bool{false, true} { // without and with an instance
		c := Checker{
			SiloURL:   func(context.Context) (string, error) { return silo.URL, nil },
			Instances: func(context.Context) (int, error) { return n, nil },
		}
		resp, err := c.TestConfiguration(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.GetOk() != wantOK || strings.Contains(resp.GetMessage(), NoInstances) == wantOK {
			t.Errorf("%d instances: ok %v, message %q", n, resp.GetOk(), resp.GetMessage())
		}
	}
}

func TestBuild(t *testing.T) {
	s := Settings{
		"general":     {"silo_api_key": "k", "wait_minutes": 5.0},
		"sabnzbd":     {"url": "sab.example.com", "api_key": "x"},
		"qbittorrent": {"url": "http://qbit.example.com", "username": "u", "password": "p"},
	}
	cfg, problems := s.Build("http://silo.example.com")
	if !cfg.Enabled || cfg.Wait != 5*time.Minute || cfg.Usenet != nil || cfg.Torrent == nil {
		t.Fatalf("got %+v", cfg)
	}
	got := map[string]bool{}
	for _, p := range problems {
		got[p.Section+"."+p.Field] = true
	}
	for _, f := range []string{"sabnzbd.url"} {
		if !got[f] {
			t.Errorf("no problem reported for %s", f)
		}
	}
	if len(problems) != 1 {
		t.Errorf("got %v", problems)
	}
}

func TestDefaults(t *testing.T) {
	cfg, problems := Settings{}.Build("http://silo.example.com")
	if cfg.Enabled || cfg.Wait != 30*time.Minute || len(problems) != 1 {
		t.Fatalf("got %+v, %v", cfg, problems)
	}
}
