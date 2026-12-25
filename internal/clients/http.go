// Package clients talks to the services the plugin connects: Silo, Radarr,
// Sonarr, SABnzbd and qBittorrent.
package clients

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// StatusError is a non-2xx answer.
type StatusError struct {
	Service string
	Status  int
}

func (e *StatusError) Error() string {
	if e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden {
		return fmt.Sprintf("%s refused the credentials (HTTP %d)", e.Service, e.Status)
	}
	return fmt.Sprintf("%s answered HTTP %d", e.Service, e.Status)
}

func newHTTP() *http.Client {
	return &http.Client{
		Timeout: 20 * time.Second,
		// Credentials must never follow a redirect to another address.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func trimBase(base string) string { return strings.TrimRight(strings.TrimSpace(base), "/") }

// send runs req and returns the body of a 2xx answer.
func send(client *http.Client, service string, req *http.Request) ([]byte, error) {
	req.Header.Set("User-Agent", "silo-plugin-upgrade-guard")
	resp, err := client.Do(req)
	if err != nil {
		// url.Error prints the whole URL, and SABnzbd's holds the API key.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("%s is not reachable: %w", service, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &StatusError{Service: service, Status: resp.StatusCode}
	}
	if err != nil {
		return nil, fmt.Errorf("%s: reading the answer: %w", service, err)
	}
	return data, nil
}

func getJSON(ctx context.Context, client *http.Client, service, address string, header http.Header, dest any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return fmt.Errorf("%s: the URL is not valid", service)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	data, err := send(client, service, req)
	if err != nil {
		return err
	}
	return unmarshal(service, data, dest)
}

func unmarshal(service string, data []byte, dest any) error {
	if err := json.Unmarshal(data, dest); err != nil {
		return fmt.Errorf("%s sent an unexpected answer; check the URL", service)
	}
	return nil
}
