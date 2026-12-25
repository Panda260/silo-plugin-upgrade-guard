package clients

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// Kind tells Radarr and Sonarr apart.
type Kind string

const (
	Radarr Kind = "Radarr"
	Sonarr Kind = "Sonarr"
)

// Target is what one Arr instance calls the file being played: a movie, or
// the episodes the file holds.
type Target struct {
	Arr      string `json:"arr"` // the instance's URL
	MovieID  int    `json:"movie_id,omitempty"`
	Episodes []int  `json:"episodes,omitempty"`
}

// QueueRecord is one download an Arr is waiting for. A season pack has one
// record per episode, all with the same DownloadID.
type QueueRecord struct {
	DownloadID string `json:"downloadId"`
	Protocol   string `json:"protocol"` // usenet or torrent
	Title      string `json:"title"`
	MovieID    int    `json:"movieId"`
	EpisodeID  int    `json:"episodeId"`
}

// Arr is one Radarr or Sonarr instance.
type Arr struct {
	kind   Kind
	base   string
	header http.Header
	http   *http.Client
}

func NewArr(kind Kind, base, key string) *Arr {
	return &Arr{kind: kind, base: trimBase(base), header: http.Header{"X-Api-Key": {key}}, http: newHTTP()}
}

// URL identifies the instance.
func (a *Arr) URL() string { return a.base }

func (a *Arr) get(ctx context.Context, p string, q url.Values, dest any) error {
	return getJSON(ctx, a.http, fmt.Sprintf("%s (%s)", a.kind, a.base), a.base+"/api/v3/"+p+"?"+q.Encode(), a.header, dest)
}

func baseName(p string) string { return path.Base(strings.ReplaceAll(p, `\`, "/")) }

// Find returns what this instance calls the file, or nil when another
// instance (or none) manages it. A download only replaces the file of the
// instance that asked for it, so this decides which queues matter.
func (a *Arr) Find(ctx context.Context, m Media) (*Target, error) {
	if a.kind == Radarr {
		if m.TMDBID == "" {
			return nil, nil
		}
		var movies []struct {
			ID   int `json:"id"`
			File *struct {
				Path string `json:"path"`
			} `json:"movieFile"`
		}
		if err := a.get(ctx, "movie", url.Values{"tmdbId": {m.TMDBID}}, &movies); err != nil {
			return nil, err
		}
		for _, movie := range movies {
			if movie.File != nil && baseName(movie.File.Path) == m.FileName {
				return &Target{Arr: a.base, MovieID: movie.ID}, nil
			}
		}
		return nil, nil
	}

	if m.TVDBID == "" {
		return nil, nil
	}
	var series []struct {
		ID int `json:"id"`
	}
	if err := a.get(ctx, "series", url.Values{"tvdbId": {m.TVDBID}}, &series); err != nil {
		return nil, err
	}
	for _, s := range series {
		var files []struct {
			ID   int    `json:"id"`
			Path string `json:"path"`
		}
		if err := a.get(ctx, "episodefile", url.Values{"seriesId": {strconv.Itoa(s.ID)}}, &files); err != nil {
			return nil, err
		}
		for _, f := range files {
			if baseName(f.Path) != m.FileName {
				continue
			}
			var episodes []struct {
				ID int `json:"id"`
			}
			if err := a.get(ctx, "episode", url.Values{"episodeFileId": {strconv.Itoa(f.ID)}}, &episodes); err != nil {
				return nil, err
			}
			t := &Target{Arr: a.base}
			for _, e := range episodes {
				t.Episodes = append(t.Episodes, e.ID)
			}
			return t, nil
		}
	}
	return nil, nil
}

// Queue lists every download the instance is waiting for.
func (a *Arr) Queue(ctx context.Context) ([]QueueRecord, error) {
	const size = 500
	var all []QueueRecord
	for page := 1; ; page++ {
		var out struct {
			Total   int           `json:"totalRecords"`
			Records []QueueRecord `json:"records"`
		}
		q := url.Values{"page": {strconv.Itoa(page)}, "pageSize": {strconv.Itoa(size)}}
		if err := a.get(ctx, "queue", q, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Records...)
		if len(out.Records) == 0 || page*size >= out.Total {
			return all, nil
		}
	}
}

// Check verifies the URL, the key and that the URL is the right application.
func (a *Arr) Check(ctx context.Context) error {
	var out struct {
		App string `json:"appName"`
	}
	if err := a.get(ctx, "system/status", nil, &out); err != nil {
		return err
	}
	if out.App != string(a.kind) {
		return fmt.Errorf("%s is %q, not %s", a.base, out.App, a.kind)
	}
	return nil
}
