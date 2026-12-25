package clients

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// Session is one live playback.
type Session struct {
	ID     string `json:"session_id"`
	FileID string `json:"media_file_id"`
	ItemID string `json:"media_item_id"`
	Type   string `json:"media_type"`
}

// Media identifies the file a session plays.
type Media struct {
	Title    string
	FileName string // base name; Silo and the Arrs mount libraries at different paths
	TMDBID   string // set for a movie
	TVDBID   string // the series' ID, set for an episode
}

// Silo reads playback sessions and catalog items. Its API key needs the
// scopes admin:monitor:read and admin:catalog:paths.
type Silo struct {
	base   string
	header http.Header
	http   *http.Client
}

func NewSilo(base, key string) *Silo {
	return &Silo{base: trimBase(base), header: http.Header{"Authorization": {"Bearer " + key}}, http: newHTTP()}
}

func (s *Silo) get(ctx context.Context, p string, q url.Values, dest any) error {
	return getJSON(ctx, s.http, "Silo", s.base+"/api/v2"+p+"?"+q.Encode(), s.header, dest)
}

// Sessions lists every live playback, paused ones included.
func (s *Silo) Sessions(ctx context.Context) ([]Session, error) {
	var all []Session
	q := url.Values{}
	for {
		var out struct {
			Items []Session `json:"items"`
			Page  struct {
				HasMore bool   `json:"has_more"`
				Next    string `json:"next_cursor"`
			} `json:"page"`
		}
		if err := s.get(ctx, "/admin/sessions", q, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Items...)
		if !out.Page.HasMore || out.Page.Next == "" || out.Page.Next == q.Get("cursor") {
			return all, nil
		}
		q.Set("cursor", out.Page.Next)
	}
}

type catalogItem struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	TMDBID   string `json:"tmdb_id"`
	TVDBID   string `json:"tvdb_id"`
	SeriesID string `json:"series_id"`
	Series   string `json:"series_title"`
	Season   *int   `json:"season_number"`
	Episode  *int   `json:"episode_number"`
	Versions []struct {
		FileID string `json:"file_id"`
		Path   string `json:"file_path"`
	} `json:"versions"`
}

func (s *Silo) item(ctx context.Context, id string) (*catalogItem, error) {
	var out struct {
		Items []catalogItem `json:"items"`
	}
	q := url.Values{"content_ids": {id}, "include_file_paths": {"true"}}
	if err := s.get(ctx, "/admin/catalog/items", q, &out); err != nil {
		return nil, err
	}
	if len(out.Items) == 0 {
		return nil, nil
	}
	return &out.Items[0], nil
}

// Media looks up the file a session plays. It returns nil when the catalog
// does not know the item or file, or when it is no movie or episode.
func (s *Silo) Media(ctx context.Context, session Session) (*Media, error) {
	item, err := s.item(ctx, session.ItemID)
	if err != nil || item == nil {
		return nil, err
	}
	m := &Media{Title: item.Title}
	for _, v := range item.Versions {
		if v.FileID == session.FileID && v.Path != "" {
			m.FileName = baseName(v.Path)
		}
	}
	if m.FileName == "" {
		return nil, nil
	}
	switch item.Type {
	case "movie":
		m.TMDBID = item.TMDBID
	case "episode":
		if item.Season != nil && item.Episode != nil {
			m.Title = fmt.Sprintf("%s S%02dE%02d", item.Series, *item.Season, *item.Episode)
		}
		if item.SeriesID == "" {
			return nil, nil
		}
		series, err := s.item(ctx, item.SeriesID)
		if err != nil || series == nil {
			return nil, err
		}
		m.TVDBID = series.TVDBID
	}
	if m.TMDBID == "" && m.TVDBID == "" {
		return nil, nil
	}
	return m, nil
}

// Check verifies the key and both scopes.
func (s *Silo) Check(ctx context.Context) error {
	if _, err := s.Sessions(ctx); err != nil {
		return err
	}
	var out struct{}
	return s.get(ctx, "/admin/catalog/items", url.Values{"limit": {"1"}, "include_file_paths": {"true"}}, &out)
}
