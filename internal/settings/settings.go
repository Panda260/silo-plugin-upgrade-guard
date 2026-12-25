// Package settings reads the plugin's configuration and builds the clients.
package settings

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/Panda260/silo-plugin-upgrade-guard/internal/clients"
	"github.com/Panda260/silo-plugin-upgrade-guard/internal/guard"
)

const defaultWait = 30 * time.Minute

// Settings are the saved values by section and field.
type Settings map[string]map[string]any

func From(entries []*pluginv1.ConfigEntry) Settings {
	s := Settings{}
	for _, e := range entries {
		s[e.GetKey()] = e.GetValue().AsMap()
	}
	return s
}

func (s Settings) text(section, field string) string {
	v, _ := s[section][field].(string)
	return strings.TrimSpace(v)
}

// Problem is a wrong setting: which field, and what to change.
type Problem struct{ Section, Field, Message string }

func validURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// Build turns the settings into a guard configuration. siloURL is the address
// Silo reported. The Arr instances are kept elsewhere.
// Incomplete services are left out and reported as problems.
func (s Settings) Build(siloURL string) (guard.Config, []Problem) {
	cfg, _, problems := s.build(siloURL)
	return cfg, problems
}

// NoInstances tells why nothing is held back although the settings are fine.
const NoInstances = "No Radarr or Sonarr instance added yet, so no download is held back. Open Upgrade Guard in the admin sidebar and add them."

type check struct {
	section, field string
	run            func(context.Context) error
}

func (s Settings) build(siloURL string) (cfg guard.Config, checks []check, problems []Problem) {
	cfg = guard.Config{Enabled: true, Wait: defaultWait}
	if v, ok := s["general"]["enabled"].(bool); ok {
		cfg.Enabled = v
	}
	if v, ok := s["general"]["wait_minutes"].(float64); ok && v >= 0 {
		cfg.Wait = time.Duration(v * float64(time.Minute))
	}

	// ready reports whether a service is set up, noting what is missing.
	ready := func(section, urlField, address string, credentials bool, credentialField, missing string) bool {
		switch {
		case address == "" && !credentials:
			return false
		case !validURL(address):
			problems = append(problems, Problem{section, urlField, "Enter the full address, including http:// or https://."})
			return false
		case !credentials:
			problems = append(problems, Problem{section, credentialField, missing})
			return false
		}
		return true
	}

	if key := s.text("general", "silo_api_key"); key == "" {
		problems = append(problems, Problem{"general", "silo_api_key", "Enter a Silo API key."})
		cfg.Enabled = false
	} else {
		silo := clients.NewSilo(siloURL, key)
		cfg.Silo = silo
		checks = append(checks, check{"general", "silo_api_key", silo.Check})
	}

	address, key := s.text("sabnzbd", "url"), s.text("sabnzbd", "api_key")
	if ready("sabnzbd", "url", address, key != "", "api_key", "Enter the API key.") {
		sab := clients.NewSABnzbd(address, key)
		cfg.Usenet = sab
		checks = append(checks, check{"sabnzbd", "url", sab.Check})
	}

	address, key = s.text("qbittorrent", "url"), s.text("qbittorrent", "api_key")
	user, password := s.text("qbittorrent", "username"), s.text("qbittorrent", "password")
	if ready("qbittorrent", "url", address, key != "" || (user != "" && password != ""), "api_key", "Enter an API key, or a user name and password.") {
		qbit := clients.NewQBittorrent(address, key, user, password)
		cfg.Torrent = qbit
		checks = append(checks, check{"qbittorrent", "url", qbit.Check})
	}
	return cfg, checks, problems
}

// Checker answers the Check Connection button.
type Checker struct {
	pluginv1.UnimplementedConfigurationChecksServer
	// SiloURL returns the address Silo reported.
	SiloURL func(context.Context) (string, error)
	// Instances counts the Radarr and Sonarr instances.
	Instances func(context.Context) (int, error)
}

func (c Checker) TestConfiguration(ctx context.Context, req *pluginv1.TestConfigurationRequest) (*pluginv1.TestConfigurationResponse, error) {
	siloURL, err := c.SiloURL(ctx)
	if err != nil {
		return &pluginv1.TestConfigurationResponse{Message: err.Error()}, nil
	}
	_, checks, problems := From(req.GetConfig()).build(siloURL)
	edited := req.GetEditedKey()
	concerns := func(section string) bool { return edited == "" || section == edited }

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	for _, c := range checks {
		if !concerns(c.section) {
			continue
		}
		wg.Go(func() {
			if err := c.run(ctx); err != nil {
				mu.Lock()
				defer mu.Unlock()
				problems = append(problems, Problem{c.section, c.field, err.Error()})
			}
		})
	}
	wg.Wait()

	// Silo drops the message of a check that passed, so this has to fail:
	// without an instance the plugin never holds anything.
	if edited == "" {
		if n, err := c.Instances(ctx); err != nil {
			problems = append(problems, Problem{"instances", "", err.Error()})
		} else if n == 0 {
			problems = append(problems, Problem{"instances", "", NoInstances})
		}
	}

	resp := &pluginv1.TestConfigurationResponse{Ok: true, FieldErrors: map[string]string{}}
	for _, p := range problems {
		if !concerns(p.Section) {
			continue
		}
		resp.Ok = false
		if edited != "" {
			resp.FieldErrors[p.Field] = p.Message
		}
		if resp.Message == "" {
			resp.Message = fmt.Sprintf("%s: %s", p.Section, p.Message)
		}
	}
	return resp, nil
}
