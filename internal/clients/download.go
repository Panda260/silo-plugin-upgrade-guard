package clients

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Status is what matters about a download.
type Status int

const (
	Gone    Status = iota // unknown to the client, or finished
	Active                // downloading or waiting for its turn
	Paused                // stopped before it finished
	Unknown               // in between, such as checking; look again later
)

// SABnzbd is a SABnzbd server.
type SABnzbd struct {
	base, key string
	http      *http.Client
}

func NewSABnzbd(base, key string) *SABnzbd {
	return &SABnzbd{base: trimBase(base), key: key, http: newHTTP()}
}

func (s *SABnzbd) call(ctx context.Context, q url.Values, dest any) error {
	q.Set("output", "json")
	q.Set("apikey", s.key)
	return getJSON(ctx, s.http, "SABnzbd", s.base+"/api?"+q.Encode(), nil, dest)
}

type sabQueue struct {
	Error string `json:"error"`
	Queue *struct {
		Slots []struct {
			ID     string `json:"nzo_id"`
			Status string `json:"status"`
		} `json:"slots"`
	} `json:"queue"`
}

// Status looks up downloads by job ID. IDs missing from the result are Gone.
func (s *SABnzbd) Status(ctx context.Context, ids []string) (map[string]Status, error) {
	var out sabQueue
	if err := s.call(ctx, url.Values{"mode": {"queue"}, "nzo_ids": {strings.Join(ids, ",")}}, &out); err != nil {
		return nil, err
	}
	if out.Queue == nil {
		return nil, fmt.Errorf("SABnzbd: %s", sabError(out.Error))
	}
	result := map[string]Status{}
	for _, slot := range out.Queue.Slots {
		switch slot.Status {
		case "Paused":
			result[slot.ID] = Paused
		case "Grabbing", "Fetching":
			result[slot.ID] = Unknown
		default:
			result[slot.ID] = Active
		}
	}
	return result, nil
}

func sabError(text string) string {
	if text == "" {
		return "unexpected answer; check the URL"
	}
	return text
}

func (s *SABnzbd) control(ctx context.Context, action, id string) error {
	var out struct {
		Status bool   `json:"status"`
		Error  string `json:"error"`
	}
	if err := s.call(ctx, url.Values{"mode": {"queue"}, "name": {action}, "value": {id}}, &out); err != nil {
		return err
	}
	if !out.Status {
		return fmt.Errorf("SABnzbd: %s", sabError(out.Error))
	}
	return nil
}

func (s *SABnzbd) Pause(ctx context.Context, id string) error  { return s.control(ctx, "pause", id) }
func (s *SABnzbd) Resume(ctx context.Context, id string) error { return s.control(ctx, "resume", id) }

// Check verifies the URL and key.
func (s *SABnzbd) Check(ctx context.Context) error {
	_, err := s.Status(ctx, []string{"none"})
	return err
}

// loginPause spaces out failed logins: qBittorrent bans an address after a
// few of them.
const loginPause = 10 * time.Minute

// QBittorrent is a qBittorrent 5 Web UI. It signs in with an API key when it
// has one, otherwise with a user name and password.
type QBittorrent struct {
	base, key, user, password string
	http                      *http.Client

	mu       sync.Mutex
	cookies  []*http.Cookie
	loginErr error
	loginAt  time.Time
}

func NewQBittorrent(base, key, user, password string) *QBittorrent {
	return &QBittorrent{base: trimBase(base), key: key, user: user, password: password, http: newHTTP()}
}

func (q *QBittorrent) login(ctx context.Context) error {
	if q.loginErr != nil && time.Since(q.loginAt) < loginPause {
		return q.loginErr
	}
	form := url.Values{"username": {q.user}, "password": {q.password}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, q.base+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("qBittorrent: the URL is not valid")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", q.base)
	resp, err := q.http.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return fmt.Errorf("qBittorrent is not reachable: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	// Before 5.2 a refused login is a 200 with the text "Fails.".
	refused := resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
		strings.HasPrefix(string(body), "Fails")
	q.loginErr = nil
	switch {
	case refused:
		q.loginErr, q.loginAt = errors.New("qBittorrent refused the user name or password"), time.Now()
		return q.loginErr
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return &StatusError{Service: "qBittorrent", Status: resp.StatusCode}
	}
	q.cookies = resp.Cookies()
	return nil
}

func (q *QBittorrent) call(ctx context.Context, method, p string, params url.Values) ([]byte, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for attempt := 0; ; attempt++ {
		if q.key == "" && q.cookies == nil {
			if err := q.login(ctx); err != nil {
				return nil, err
			}
		}
		address, body := q.base+"/api/v2/"+p, ""
		if method == http.MethodGet {
			address += "?" + params.Encode()
		} else {
			body = params.Encode()
		}
		req, err := http.NewRequestWithContext(ctx, method, address, strings.NewReader(body))
		if err != nil {
			return nil, errors.New("qBittorrent: the URL is not valid")
		}
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if q.key != "" {
			req.Header.Set("Authorization", "Bearer "+q.key)
		}
		for _, c := range q.cookies {
			req.AddCookie(c)
		}
		data, err := send(q.http, "qBittorrent", req)
		var status *StatusError
		expired := errors.As(err, &status) && (status.Status == http.StatusForbidden || status.Status == http.StatusUnauthorized)
		if expired && q.key == "" && attempt == 0 {
			q.cookies = nil // the session ended; sign in again once
			continue
		}
		return data, err
	}
}

// Status looks up torrents by info hash.
func (q *QBittorrent) Status(ctx context.Context, ids []string) (map[string]Status, error) {
	data, err := q.call(ctx, http.MethodGet, "torrents/info", url.Values{"hashes": {strings.Join(ids, "|")}})
	if err != nil {
		return nil, err
	}
	var torrents []struct {
		Hash  string `json:"hash"`
		State string `json:"state"`
	}
	if err := unmarshal("qBittorrent", data, &torrents); err != nil {
		return nil, err
	}
	result := map[string]Status{}
	for _, t := range torrents {
		result[strings.ToLower(t.Hash)] = torrentStatus(t.State)
	}
	return result, nil
}

func torrentStatus(state string) Status {
	switch state {
	case "downloading", "stalledDL", "queuedDL", "forcedDL", "metaDL", "forcedMetaDL":
		return Active
	case "stoppedDL", "pausedDL":
		return Paused
	case "uploading", "stalledUP", "queuedUP", "forcedUP", "stoppedUP", "pausedUP", "checkingUP":
		return Gone // complete: stopping it would only stop the seeding
	}
	return Unknown
}

func (q *QBittorrent) Pause(ctx context.Context, id string) error {
	_, err := q.call(ctx, http.MethodPost, "torrents/stop", url.Values{"hashes": {id}})
	return err
}

func (q *QBittorrent) Resume(ctx context.Context, id string) error {
	_, err := q.call(ctx, http.MethodPost, "torrents/start", url.Values{"hashes": {id}})
	return err
}

// Check verifies the URL and credentials.
func (q *QBittorrent) Check(ctx context.Context) error {
	_, err := q.Status(ctx, []string{strings.Repeat("0", 40)})
	return err
}
