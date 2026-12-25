package guard

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/Panda260/silo-plugin-upgrade-guard/internal/clients"
)

type fakeSilo struct {
	sessions []clients.Session
	err      error
}

func (s *fakeSilo) Sessions(context.Context) ([]clients.Session, error) { return s.sessions, s.err }
func (s *fakeSilo) Media(_ context.Context, x clients.Session) (*clients.Media, error) {
	return &clients.Media{Title: x.ItemID, FileName: x.FileID}, nil
}

type fakeArr struct {
	url   string
	files map[string]clients.Target
	queue []clients.QueueRecord
	err   error
}

func (a *fakeArr) URL() string { return a.url }
func (a *fakeArr) Find(_ context.Context, m clients.Media) (*clients.Target, error) {
	if t, ok := a.files[m.FileName]; ok && a.err == nil {
		t.Arr = a.url
		return &t, nil
	}
	return nil, a.err
}
func (a *fakeArr) Queue(context.Context) ([]clients.QueueRecord, error) { return a.queue, a.err }

type fakeClient struct {
	status         map[string]clients.Status
	stubborn       bool // Pause has no effect
	pauses, starts int
	err            error
}

func (c *fakeClient) Status(_ context.Context, ids []string) (map[string]clients.Status, error) {
	out := map[string]clients.Status{}
	for _, id := range ids {
		if s, ok := c.status[id]; ok {
			out[id] = s
		}
	}
	return out, c.err
}
func (c *fakeClient) Pause(_ context.Context, id string) error {
	c.pauses++
	if !c.stubborn {
		c.status[id] = clients.Paused
	}
	return nil
}
func (c *fakeClient) Resume(_ context.Context, id string) error {
	c.starts++
	c.status[id] = clients.Active
	return nil
}

type memory struct{ data []byte }

func (m *memory) Load(context.Context) ([]byte, error)   { return m.data, nil }
func (m *memory) Save(_ context.Context, d []byte) error { m.data = d; return nil }

type world struct {
	t              *testing.T
	now            time.Time
	silo           *fakeSilo
	hd, uhd, shows *fakeArr
	sab, qbit      *fakeClient
	store          *memory
	guard          *Guard
	cfg            Config
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, now: time.Unix(1_800_000_000, 0), silo: &fakeSilo{}, store: &memory{},
		hd:    &fakeArr{url: "hd", files: map[string]clients.Target{"f1": {MovieID: 7}}},
		uhd:   &fakeArr{url: "uhd", files: map[string]clients.Target{"f2": {MovieID: 7}}},
		shows: &fakeArr{url: "shows", files: map[string]clients.Target{"e1": {Episodes: []int{31}}}},
		sab:   &fakeClient{status: map[string]clients.Status{}},
		qbit:  &fakeClient{status: map[string]clients.Status{}},
	}
	w.cfg = Config{Enabled: true, Wait: 30 * time.Minute, Silo: w.silo, Arrs: []Arr{w.hd, w.uhd, w.shows}, Usenet: w.sab, Torrent: w.qbit}
	w.restart()
	return w
}

func (w *world) restart() {
	w.guard = New(w.store, slog.New(slog.DiscardHandler))
	w.guard.now = func() time.Time { return w.now }
	w.guard.sleep = func(time.Duration) {}
}

func (w *world) watch(files ...string) {
	w.silo.sessions = nil
	for _, f := range files {
		w.silo.sessions = append(w.silo.sessions, clients.Session{ID: "s" + f, FileID: f, ItemID: "item-" + f})
	}
}

func (w *world) after(d time.Duration) {
	w.t.Helper()
	w.now = w.now.Add(d)
	if err := w.guard.Reconcile(context.Background(), w.cfg); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) want(c *fakeClient, id string, s clients.Status) {
	w.t.Helper()
	if c.status[id] != s {
		w.t.Fatalf("%s has status %v, want %v", id, c.status[id], s)
	}
}

func (w *world) queueHD() {
	w.hd.queue = []clients.QueueRecord{{DownloadID: "job", Protocol: "usenet", MovieID: 7}}
	w.sab.status["job"] = clients.Active
}

func TestHoldsUntilWaitAfterPlaybackEnds(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.after(0)
	w.want(w.sab, "job", clients.Active)
	w.watch("f1")
	w.after(0)
	w.want(w.sab, "job", clients.Paused)
	w.after(3 * time.Hour) // still watching or paused
	w.want(w.sab, "job", clients.Paused)
	w.watch()
	w.after(29 * time.Minute)
	w.want(w.sab, "job", clients.Paused)
	w.after(time.Minute)
	w.want(w.sab, "job", clients.Active)
	if w.sab.pauses != 1 || w.sab.starts != 1 || len(w.guard.state.Holds) != 0 {
		t.Fatalf("pauses %d, starts %d, holds %v", w.sab.pauses, w.sab.starts, w.guard.state.Holds)
	}
}

func TestHeldShowsWhatWaits(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.hd.queue[0].Title = "release"
	w.after(0)
	if len(w.guard.Held()) != 0 {
		t.Fatal("nothing is held yet")
	}
	w.watch("f1")
	w.after(0)
	got := w.guard.Held()
	if len(got) != 1 || got[0].Title != "release" || !got[0].Playing || got[0].Watching[0] != "item-f1" {
		t.Fatalf("got %+v", got)
	}
	ended := w.now
	w.watch()
	w.after(10 * time.Minute)
	if got = w.guard.Held(); len(got) != 1 || got[0].Playing || !got[0].Until.Equal(ended.Add(30*time.Minute)) {
		t.Fatalf("got %+v", got)
	}
	w.after(20 * time.Minute)
	if len(w.guard.Held()) != 0 {
		t.Fatal("still shown after it was resumed")
	}
}

func TestWatchingAgainRestartsTheWait(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.watch("f1")
	w.after(0)
	w.watch()
	w.after(20 * time.Minute)
	w.watch("f1")
	w.after(time.Minute)
	w.watch()
	w.after(20 * time.Minute)
	w.want(w.sab, "job", clients.Paused)
	w.after(10 * time.Minute)
	w.want(w.sab, "job", clients.Active)
}

func TestDownloadArrivingDuringTheWaitIsHeld(t *testing.T) {
	w := newWorld(t)
	w.watch("f1")
	w.after(0)
	w.watch()
	w.queueHD()
	w.after(10 * time.Minute)
	w.want(w.sab, "job", clients.Paused)
}

func TestOtherInstanceOfTheSameMovieGoesOn(t *testing.T) {
	w := newWorld(t)
	w.uhd.queue = []clients.QueueRecord{{DownloadID: "uhd-job", Protocol: "usenet", MovieID: 7}}
	w.sab.status["uhd-job"] = clients.Active
	w.watch("f1")
	w.after(0)
	w.want(w.sab, "uhd-job", clients.Active)
}

func TestTwoViewersOfOneFile(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.silo.sessions = []clients.Session{{ID: "a", FileID: "f1", ItemID: "m"}, {ID: "b", FileID: "f1", ItemID: "m"}}
	w.after(0)
	w.silo.sessions = w.silo.sessions[:1]
	w.after(time.Hour)
	w.want(w.sab, "job", clients.Paused)
}

func TestSeasonPackAsTorrent(t *testing.T) {
	w := newWorld(t)
	w.shows.queue = []clients.QueueRecord{
		{DownloadID: "ABCD", Protocol: "torrent", EpisodeID: 30},
		{DownloadID: "ABCD", Protocol: "torrent", EpisodeID: 31},
		{DownloadID: "EEEE", Protocol: "torrent", EpisodeID: 32},
	}
	w.qbit.status["abcd"], w.qbit.status["eeee"] = clients.Active, clients.Active
	w.watch("e1")
	w.after(0)
	w.want(w.qbit, "abcd", clients.Paused)
	w.want(w.qbit, "eeee", clients.Active)
	w.watch()
	w.after(30 * time.Minute)
	w.want(w.qbit, "abcd", clients.Active)
}

func TestManualActionsWin(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.sab.status["job"] = clients.Paused // paused by the administrator
	w.watch("f1")
	w.after(0)
	w.watch()
	w.after(time.Hour)
	w.want(w.sab, "job", clients.Paused)

	w.sab.status["job"] = clients.Active
	w.watch("f1")
	w.after(0)
	w.want(w.sab, "job", clients.Paused)
	w.sab.status["job"] = clients.Active // resumed by the administrator
	w.after(time.Minute)
	w.after(time.Minute)
	w.want(w.sab, "job", clients.Active)
	w.sab.status["job"] = clients.Paused // and paused again
	w.watch()
	w.after(time.Hour)
	w.want(w.sab, "job", clients.Paused)
}

func TestRestartKeepsTheHold(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.watch("f1")
	w.after(0)
	w.watch()
	w.restart()
	w.after(10 * time.Minute)
	w.want(w.sab, "job", clients.Paused)
	w.restart()
	w.after(20 * time.Minute)
	w.want(w.sab, "job", clients.Active)
}

func TestCrashBetweenStoringAndPausing(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.store.data = []byte(`{"files":{},"holds":{"usenet:job":{"title":"x","files":["f1"],"phase":"pausing"}}}`)
	w.sab.status["job"] = clients.Paused
	w.after(0)
	w.want(w.sab, "job", clients.Active)
}

func TestGivesUpOnADownloadThatKeepsRunning(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.sab.stubborn = true
	w.watch("f1")
	for range 20 {
		w.after(time.Minute)
	}
	if w.sab.pauses != maxAttempts {
		t.Fatalf("paused %d times, want %d", w.sab.pauses, maxAttempts)
	}
}

func TestTurningItOffReleases(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.watch("f1")
	w.after(0)
	w.cfg.Enabled = false
	w.after(time.Second)
	w.want(w.sab, "job", clients.Active)
}

func TestSiloOutage(t *testing.T) {
	w := newWorld(t)
	w.cfg.Wait = 0
	w.queueHD()
	w.watch("f1")
	w.after(0)
	w.silo.err = errors.New("down")
	w.silo.sessions = nil
	w.now = w.now.Add(4 * time.Minute)
	if err := w.guard.Reconcile(context.Background(), w.cfg); err == nil {
		t.Fatal("the outage was not reported")
	}
	w.want(w.sab, "job", clients.Paused)
	w.now = w.now.Add(2 * time.Minute)
	_ = w.guard.Reconcile(context.Background(), w.cfg)
	w.want(w.sab, "job", clients.Active)
}

func TestArrAndClientOutagesKeepTheHold(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.watch("f1")
	w.after(0)
	w.hd.err, w.sab.err = errors.New("down"), errors.New("down")
	w.guard.Forget()
	w.now = w.now.Add(time.Hour)
	_ = w.guard.Reconcile(context.Background(), w.cfg)
	w.want(w.sab, "job", clients.Paused)
	w.hd.err, w.sab.err = nil, nil
	w.after(time.Minute)
	w.want(w.sab, "job", clients.Paused)
	w.watch()
	w.after(time.Hour)
	w.want(w.sab, "job", clients.Active)
}

func TestFinishedDownloadIsForgotten(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.watch("f1")
	w.after(0)
	delete(w.sab.status, "job")
	w.after(time.Minute)
	if len(w.guard.state.Holds) != 0 || w.sab.starts != 0 {
		t.Fatal("a finished download was kept or resumed")
	}
}

func TestNewPlaybackHoldsAgainAfterResumingByHand(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.watch("f1")
	w.after(0)
	w.sab.status["job"] = clients.Active // resumed by hand
	w.after(time.Minute)
	w.after(time.Minute)
	w.want(w.sab, "job", clients.Active) // the same playback goes on
	if got := w.guard.Held(); len(got) != 1 || got[0].Outcome != Resumed {
		t.Fatalf("got %+v", got)
	}
	w.restart()
	w.after(time.Minute)
	w.want(w.sab, "job", clients.Active) // also after a restart

	w.silo.sessions[0].ID = "new"
	w.after(time.Minute)
	w.want(w.sab, "job", clients.Paused)
	if got := w.guard.Held(); len(got) != 1 || got[0].Outcome != Waiting {
		t.Fatalf("got %+v", got)
	}
	w.watch()
	w.after(30 * time.Minute)
	w.want(w.sab, "job", clients.Active)
}

func TestNewPlaybackLeavesPausedByHandAlone(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.watch("f1")
	w.after(0)
	w.sab.status["job"] = clients.Active
	w.after(time.Minute)
	w.sab.status["job"] = clients.Paused // and paused again by hand
	w.silo.sessions[0].ID = "new"
	w.after(time.Minute)
	w.watch()
	w.after(time.Hour)
	w.want(w.sab, "job", clients.Paused)
}

// resume asks for the download while a Reconcile runs elsewhere.
func (w *world) resume(key string) error {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return w.guard.Resume(ctx, key, func() { _ = w.guard.Reconcile(ctx, w.cfg) })
}

func TestResumeOnRequest(t *testing.T) {
	w := newWorld(t)
	w.queueHD()
	w.watch("f1")
	w.after(0)
	key := w.guard.Held()[0].Key
	if err := w.resume(key); err != nil {
		t.Fatal(err)
	}
	w.want(w.sab, "job", clients.Active)
	if got := w.guard.Held(); len(got) != 1 || got[0].Outcome != Resumed {
		t.Fatalf("got %+v", got)
	}
	w.after(time.Minute)
	w.want(w.sab, "job", clients.Active)
	w.silo.sessions[0].ID = "new"
	w.after(time.Minute)
	w.want(w.sab, "job", clients.Paused)

	w.sab.err = errors.New("down")
	if err := w.resume(key); err == nil {
		t.Fatal("no error although SABnzbd is down")
	}
	w.sab.err = nil
	w.after(time.Minute) // the failed request must not come back
	w.want(w.sab, "job", clients.Paused)
}
