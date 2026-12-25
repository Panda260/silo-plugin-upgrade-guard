// Package guard decides which downloads wait while someone is watching.
//
// A file is protected while a session plays it, paused or not, and for Wait
// after its last session ended. Downloads that would replace a protected file
// are paused, and resumed when no file they replace is protected any more.
package guard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Panda260/silo-plugin-upgrade-guard/internal/clients"
)

const (
	// retryFind is how often a file no Arr claimed is looked up again.
	retryFind = 10 * time.Minute
	// siloGrace is how long an unreachable Silo keeps files protected when
	// Wait is shorter. Past it, protection runs out as if nobody watched, so
	// a broken API key cannot leave downloads paused for good.
	siloGrace = 5 * time.Minute
	// saveEvery bounds how old the stored "last seen" times get.
	saveEvery = time.Minute
	// maxAttempts ends the tries to pause a download that keeps running, such
	// as a SABnzbd job with priority Force.
	maxAttempts = 5
)

// Silo is the media server.
type Silo interface {
	Sessions(ctx context.Context) ([]clients.Session, error)
	Media(ctx context.Context, s clients.Session) (*clients.Media, error)
}

// Arr is a Radarr or Sonarr instance.
type Arr interface {
	URL() string
	Find(ctx context.Context, m clients.Media) (*clients.Target, error)
	Queue(ctx context.Context) ([]clients.QueueRecord, error)
}

// Downloader is a download client.
type Downloader interface {
	Status(ctx context.Context, ids []string) (map[string]clients.Status, error)
	Pause(ctx context.Context, id string) error
	Resume(ctx context.Context, id string) error
}

// Store keeps the guard's memory across restarts.
type Store interface {
	Load(ctx context.Context) ([]byte, error)
	Save(ctx context.Context, data []byte) error
}

// Config is what the administrator set up.
type Config struct {
	Enabled bool // false releases every held download
	Wait    time.Duration
	Silo    Silo
	Arrs    []Arr
	Usenet  Downloader // nil when not configured
	Torrent Downloader // nil when not configured
}

// file is a protected file, keyed by Silo's file ID.
type file struct {
	Title    string           `json:"title"`
	LastSeen time.Time        `json:"last_seen"`
	Targets  []clients.Target `json:"targets,omitempty"`
	// Checked is when the Arrs were last asked; zero asks again next time.
	Checked  time.Time `json:"checked"`
	sessions []string  // that play it, by the latest list
}

type phase string

const (
	pausing phase = "pausing" // stored before the call, so a crash cannot orphan the pause
	held    phase = "held"
	left    phase = "left" // resumed by hand, or it cannot be paused
)

// hold is a download the guard acted on, keyed by protocol and ID.
type hold struct {
	Title    string   `json:"title"`
	Files    []string `json:"files"`
	Phase    phase    `json:"phase"`
	Attempts int      `json:"attempts,omitempty"`
	// Ignore holds the sessions that ran when the download was resumed by
	// hand. Any other session of its files holds it again.
	Ignore []string `json:"ignore,omitempty"`
	active bool     // downloading, by the latest status
}

type state struct {
	Files map[string]*file `json:"files"`
	Holds map[string]*hold `json:"holds"`
}

// Outcome says what became of a download the guard wanted to hold.
type Outcome string

const (
	Waiting Outcome = "waiting"
	Resumed Outcome = "resumed" // by hand, so it goes on
	Failed  Outcome = "failed"  // it kept running after every pause
)

// Held is a download the guard acted on for a protected file.
type Held struct {
	Key      string // for Resume
	Outcome  Outcome
	Title    string    // the release
	Watching []string  // the titles it waits for
	Playing  bool      // false once playback ended and only the wait runs
	Until    time.Time // when it resumes if nobody plays the titles again
}

// Guard holds the state. Its methods must not run concurrently, except Held.
type Guard struct {
	store Store
	log   *slog.Logger
	now   func() time.Time
	sleep func(time.Duration)

	state  *state
	siloOK time.Time
	saved  time.Time

	mu    sync.Mutex
	held  []Held
	asked []request
}

// request is a download the administrator wants to go on.
type request struct {
	ctx  context.Context
	key  string
	done chan error
}

// Resume lets a held download go on, like resuming it by hand in the download
// client. The next Reconcile does it; wake has to start one. Resume may run
// concurrently with it.
func (g *Guard) Resume(ctx context.Context, key string, wake func()) error {
	r := request{ctx, key, make(chan error, 1)}
	g.mu.Lock()
	g.asked = append(g.asked, r)
	g.mu.Unlock()
	wake()
	select {
	case err := <-r.done:
		return err
	case <-ctx.Done():
		return errors.New("the download was not resumed in time, try again")
	}
}

// takeAsked returns the requests someone still waits for.
func (g *Guard) takeAsked() []request {
	g.mu.Lock()
	defer g.mu.Unlock()
	list := slices.DeleteFunc(g.asked, func(r request) bool { return r.ctx.Err() != nil })
	g.asked = nil
	return list
}

// answer tells each request how the run went.
func (g *Guard) answer(asked []request, err error) {
	for _, r := range asked {
		switch h := g.state.Holds[r.key]; {
		case h == nil || h.Phase == left:
			r.done <- nil
		case err != nil:
			r.done <- err
		default:
			r.done <- errors.New("the download could not be resumed")
		}
	}
}

// Held lists the downloads that waited after the latest Reconcile, and those
// that go on although their title is being watched.
func (g *Guard) Held() []Held {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.held
}

func (g *Guard) publish(wait time.Duration) {
	list := []Held{}
	for k, h := range g.state.Holds {
		v := Held{Key: k, Title: h.Title, Outcome: Waiting}
		switch {
		case h.Phase == held:
		case h.Phase == left && h.active && g.protected(h):
			v.Outcome = Resumed
			if h.gaveUp() {
				v.Outcome = Failed
			}
		default:
			continue
		}
		for _, id := range h.Files {
			f := g.state.Files[id]
			if f == nil {
				continue
			}
			if !slices.Contains(v.Watching, f.Title) {
				v.Watching = append(v.Watching, f.Title)
			}
			v.Playing = v.Playing || len(f.sessions) > 0
			if until := f.LastSeen.Add(wait); until.After(v.Until) {
				v.Until = until
			}
		}
		list = append(list, v)
	}
	slices.SortFunc(list, func(a, b Held) int { return strings.Compare(a.Title, b.Title) })
	g.mu.Lock()
	g.held = list
	g.mu.Unlock()
}

func New(store Store, log *slog.Logger) *Guard {
	return &Guard{store: store, log: log, now: time.Now, sleep: time.Sleep}
}

// Forget makes the next Reconcile ask every Arr again, for changed settings.
func (g *Guard) Forget() {
	if g.state != nil {
		for _, f := range g.state.Files {
			f.Checked = time.Time{}
		}
	}
}

func (g *Guard) load(ctx context.Context) error {
	if g.state != nil {
		return nil
	}
	data, err := g.store.Load(ctx)
	if err != nil {
		return fmt.Errorf("reading the stored state: %w", err)
	}
	s := &state{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, s); err != nil {
			return fmt.Errorf("reading the stored state: %w", err)
		}
	}
	if s.Files == nil {
		s.Files = map[string]*file{}
	}
	if s.Holds == nil {
		s.Holds = map[string]*hold{}
	}
	g.state, g.siloOK = s, g.now()
	g.Forget()
	return nil
}

func (g *Guard) save(ctx context.Context) error {
	data, err := json.Marshal(g.state)
	if err != nil {
		return err
	}
	if err := g.store.Save(ctx, data); err != nil {
		return fmt.Errorf("storing the state: %w", err)
	}
	g.saved = g.now()
	return nil
}

// Reconcile compares what is being watched with what is being downloaded and
// pauses or resumes accordingly. Problems with one service do not stop the
// work on the others; they come back joined.
func (g *Guard) Reconcile(ctx context.Context, cfg Config) (err error) {
	if err := g.load(ctx); err != nil {
		return err
	}
	asked := g.takeAsked()
	defer func() {
		g.publish(cfg.Wait)
		g.answer(asked, err)
	}()
	var errs []error
	if cfg.Enabled {
		errs = append(errs, g.watch(ctx, cfg)...)
	} else {
		clear(g.state.Files)
	}
	wanted, err := g.wanted(ctx, cfg)
	errs = append(errs, err)
	errs = append(errs,
		g.apply(ctx, "usenet", cfg.Usenet, wanted, asked),
		g.apply(ctx, "torrent", cfg.Torrent, wanted, asked))
	if g.now().Sub(g.saved) >= saveEvery && len(g.state.Files)+len(g.state.Holds) > 0 {
		errs = append(errs, g.save(ctx))
	}
	return errors.Join(errs...)
}

// watch refreshes the protected files from the live sessions.
func (g *Guard) watch(ctx context.Context, cfg Config) (errs []error) {
	now := g.now()
	sessions, err := cfg.Silo.Sessions(ctx)
	if err != nil {
		errs = append(errs, err)
		if now.Sub(g.siloOK) < siloGrace {
			return errs
		}
	} else {
		g.siloOK = now
	}
	seen := map[string][]string{}
	for _, s := range sessions {
		if s.FileID == "" || s.ItemID == "" || (s.Type != "" && s.Type != "movie" && s.Type != "episode") {
			continue
		}
		seen[s.FileID] = append(seen[s.FileID], s.ID)
		f := g.state.Files[s.FileID]
		if f == nil {
			f = &file{}
			g.state.Files[s.FileID] = f
		}
		f.LastSeen = now
		if !f.Checked.IsZero() && (len(f.Targets) > 0 || now.Sub(f.Checked) < retryFind) {
			continue
		}
		if err := g.find(ctx, cfg, s, f); err != nil {
			errs = append(errs, err)
		}
	}
	for id, f := range g.state.Files {
		f.sessions = seen[id]
		if len(f.sessions) == 0 && now.Sub(f.LastSeen) >= cfg.Wait {
			delete(g.state.Files, id)
		}
	}
	return errs
}

// find asks every Arr whether it manages the file. One that does not answer
// keeps its earlier target and is asked again next time.
func (g *Guard) find(ctx context.Context, cfg Config, s clients.Session, f *file) error {
	media, err := cfg.Silo.Media(ctx, s)
	if err != nil {
		return err
	}
	if media == nil {
		f.Checked = g.now()
		return nil
	}
	f.Title = media.Title
	var errs []error
	var targets []clients.Target
	for _, arr := range cfg.Arrs {
		t, err := arr.Find(ctx, *media)
		if err != nil {
			errs = append(errs, err)
			for _, old := range f.Targets {
				if old.Arr == arr.URL() {
					targets = append(targets, old)
				}
			}
			continue
		}
		if t != nil {
			targets = append(targets, *t)
		}
	}
	f.Targets = targets
	if len(errs) == 0 {
		f.Checked = g.now()
		if len(targets) == 0 {
			g.log.Info("no Radarr or Sonarr manages the file being watched", "title", f.Title)
		}
	}
	return errors.Join(errs...)
}

func key(protocol, id string) string {
	if protocol == "torrent" {
		id = strings.ToLower(id) // the Arrs store hashes in upper case
	}
	return protocol + ":" + id
}

// wanted lists the downloads that would replace a protected file, with the
// files each would replace.
func (g *Guard) wanted(ctx context.Context, cfg Config) (map[string]*hold, error) {
	wanted := map[string]*hold{}
	var errs []error
	for _, arr := range cfg.Arrs {
		movies, episodes := map[int][]string{}, map[int][]string{}
		for id, f := range g.state.Files {
			for _, t := range f.Targets {
				if t.Arr != arr.URL() {
					continue
				}
				if t.MovieID != 0 {
					movies[t.MovieID] = append(movies[t.MovieID], id)
				}
				for _, e := range t.Episodes {
					episodes[e] = append(episodes[e], id)
				}
			}
		}
		if len(movies)+len(episodes) == 0 {
			continue
		}
		queue, err := arr.Queue(ctx)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, r := range queue {
			files := slices.Concat(movies[r.MovieID], episodes[r.EpisodeID])
			if r.DownloadID == "" || len(files) == 0 {
				continue
			}
			k := key(r.Protocol, r.DownloadID)
			if wanted[k] == nil {
				wanted[k] = &hold{Title: r.Title}
			}
			for _, id := range files {
				if !slices.Contains(wanted[k].Files, id) {
					wanted[k].Files = append(wanted[k].Files, id)
				}
			}
		}
	}
	return wanted, errors.Join(errs...)
}

func (g *Guard) protected(h *hold) bool {
	return slices.ContainsFunc(h.Files, func(id string) bool { return g.state.Files[id] != nil })
}

func (h *hold) gaveUp() bool { return h.Attempts > maxAttempts }

// sessions lists the playbacks of the files a download would replace.
func (g *Guard) sessions(h *hold) (ids []string) {
	for _, id := range h.Files {
		if f := g.state.Files[id]; f != nil {
			ids = append(ids, f.sessions...)
		}
	}
	return ids
}

// apply brings one download client in line with wanted.
func (g *Guard) apply(ctx context.Context, protocol string, client Downloader, wanted map[string]*hold, asked []request) error {
	if client == nil {
		return nil
	}
	var ids []string
	collect := func(m map[string]*hold) {
		for k := range m {
			if id, ok := strings.CutPrefix(k, protocol+":"); ok && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	collect(wanted)
	collect(g.state.Holds)
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	status, err := client.Status(ctx, ids)
	if err != nil {
		return err
	}

	var errs []error
	changed := false
	for _, id := range ids {
		k := key(protocol, id)
		h, want, now := g.state.Holds[k], wanted[k], status[id]
		if h != nil && want != nil {
			for _, f := range want.Files {
				if !slices.Contains(h.Files, f) {
					h.Files, changed = append(h.Files, f), true
				}
			}
		}
		if h != nil {
			h.active = now == clients.Active
			// Resuming by hand counts for the playbacks of that moment.
			if h.Phase == left && !h.gaveUp() && h.active && want != nil &&
				slices.ContainsFunc(g.sessions(h), func(s string) bool { return !slices.Contains(h.Ignore, s) }) {
				h.Phase, h.Attempts, h.Ignore = pausing, 0, nil
			}
		}
		if h != nil && h.Phase != left && now == clients.Paused &&
			slices.ContainsFunc(asked, func(r request) bool { return r.key == k }) {
			if err := client.Resume(ctx, id); err != nil {
				errs = append(errs, err)
				continue
			}
			g.log.Info("resumed download on request", "download", h.Title)
			h.Phase, h.Attempts, h.Ignore, h.active, changed = left, 0, g.sessions(h), true, true
			continue
		}
		switch {
		case h == nil && now == clients.Active:
			// Already paused downloads are not recorded: whoever paused them
			// decides when they go on.
			h = &hold{Title: want.Title, Files: want.Files, Phase: pausing}
			g.state.Holds[k] = h
			if err := g.pause(ctx, client, id, h); err != nil {
				errs = append(errs, err)
			}
			changed = true
		case h == nil:
		case now == clients.Gone:
			delete(g.state.Holds, k)
			changed = true
		case h.Phase == left || now == clients.Unknown:
		case !g.protected(h):
			if now == clients.Paused {
				if err := client.Resume(ctx, id); err != nil {
					errs = append(errs, err)
					continue // still held, so the next run tries again
				}
				g.log.Info("resumed download", "download", h.Title)
			}
			delete(g.state.Holds, k)
			changed = true
		case now == clients.Paused:
			if h.Phase == pausing {
				h.Phase, changed = held, true
			}
		case h.Phase == held:
			g.log.Info("download was resumed by hand, leaving it alone", "download", h.Title)
			h.Phase, h.Attempts, h.Ignore, changed = left, 0, g.sessions(h), true
		default: // still running although it should be paused
			if err := g.pause(ctx, client, id, h); err != nil {
				errs = append(errs, err)
			}
			changed = true
		}
	}
	if changed {
		errs = append(errs, g.save(ctx))
	}
	return errors.Join(errs...)
}

// pause stops a download and confirms that it stopped.
func (g *Guard) pause(ctx context.Context, client Downloader, id string, h *hold) error {
	if h.Attempts++; h.gaveUp() {
		g.log.Warn("download keeps running after several pauses, giving up", "download", h.Title)
		h.Phase = left
		return nil
	}
	if err := g.save(ctx); err != nil {
		h.Attempts--
		return err
	}
	if err := client.Pause(ctx, id); err != nil {
		return err
	}
	for range 3 {
		status, err := client.Status(ctx, []string{id})
		if err != nil {
			return err
		}
		if status[id] == clients.Paused {
			h.Phase = held
			g.log.Info("paused download while its title is being watched", "download", h.Title)
			return nil
		}
		g.sleep(time.Second)
	}
	return nil // the next run looks again
}
