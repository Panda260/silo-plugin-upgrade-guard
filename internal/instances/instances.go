// Package instances keeps the list of Radarr and Sonarr instances and serves
// the admin page that edits it. Silo's settings form only has fixed fields, so
// a list of any length needs a page of its own.
package instances

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/httproute"

	"github.com/Panda260/silo-plugin-upgrade-guard/internal/clients"
	"github.com/Panda260/silo-plugin-upgrade-guard/internal/guard"
)

const (
	stateKey      = "instances"
	checkTimeout  = 8 * time.Second
	resumeTimeout = 20 * time.Second
)

//go:embed web
var webFiles embed.FS

// Instance is one Radarr or Sonarr.
type Instance struct {
	ID   string       `json:"id"`
	Kind clients.Kind `json:"kind"`
	Name string       `json:"name"`
	URL  string       `json:"url"`
	Key  string       `json:"api_key"`
}

// Client returns the instance's API client.
func (i Instance) Client() *clients.Arr { return clients.NewArr(i.Kind, i.URL, i.Key) }

// Store is the plugin's encrypted storage in Silo.
type Store interface {
	Read(ctx context.Context, key string) ([]byte, error)
	// Update applies change to the stored value. It may call change again when
	// someone else wrote in between.
	Update(ctx context.Context, key string, change func([]byte) ([]byte, error)) error
}

// Server answers the page's HTTP routes.
type Server struct {
	pluginv1.UnimplementedHttpRoutesServer

	store   Store
	changed func()
	held    func() []guard.Held
	resume  func(ctx context.Context, key string) error
}

// New returns the page's server. It calls changed after every edit, and held
// for the downloads that wait right now. resume lets one of them go on.
func New(store Store, changed func(), held func() []guard.Held, resume func(ctx context.Context, key string) error) *Server {
	return &Server{store: store, changed: changed, held: held, resume: resume}
}

func decode(data []byte) ([]Instance, error) {
	var list []Instance
	if len(data) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("reading the stored instances: %w", err)
	}
	return list, nil
}

// List returns every instance.
func (s *Server) List(ctx context.Context) ([]Instance, error) {
	data, err := s.store.Read(ctx, stateKey)
	if err != nil {
		return nil, err
	}
	return decode(data)
}

func (s *Server) update(ctx context.Context, edit func([]Instance) ([]Instance, error)) error {
	err := s.store.Update(ctx, stateKey, func(data []byte) ([]byte, error) {
		list, err := decode(data)
		if err != nil {
			return nil, err
		}
		if list, err = edit(list); err != nil {
			return nil, err
		}
		return json.Marshal(list)
	})
	if err == nil {
		s.changed()
	}
	return err
}

// inputError is something the administrator has to correct.
type inputError string

func (e inputError) Error() string { return string(e) }

const errGone = inputError("This instance no longer exists. Reload the page.")

// verify cleans up in, adds the stored key when none was entered, and makes
// sure the instance answers.
func (s *Server) verify(ctx context.Context, in *Instance) error {
	in.Name, in.Key = strings.TrimSpace(in.Name), strings.TrimSpace(in.Key)
	in.URL = strings.TrimRight(strings.TrimSpace(in.URL), "/")
	if in.Kind != clients.Radarr && in.Kind != clients.Sonarr {
		return inputError("Choose Radarr or Sonarr.")
	}
	if u, err := url.Parse(in.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return inputError("Enter the full address, for example http://radarr.example.com.")
	}
	if in.Name == "" {
		in.Name = string(in.Kind)
	}
	list, err := s.List(ctx)
	if err != nil {
		return err
	}
	if in.ID != "" && in.Key == "" {
		i := slices.IndexFunc(list, func(o Instance) bool { return o.ID == in.ID })
		if i < 0 {
			return errGone
		}
		// The stored key only goes to the address it was entered for.
		if list[i].URL != in.URL {
			return inputError("Enter the API key again, because the address changed.")
		}
		in.Key = list[i].Key
	}
	if in.Key == "" {
		return inputError("Enter the API key.")
	}
	checkCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	if err := in.Client().Check(checkCtx); err != nil {
		return inputError(err.Error())
	}
	return nil
}

// save adds in, or replaces the instance with its ID, once it answers.
func (s *Server) save(ctx context.Context, in Instance) error {
	if err := s.verify(ctx, &in); err != nil {
		return err
	}
	isNew := in.ID == ""
	if isNew {
		in.ID = rand.Text()
	}
	return s.update(ctx, func(list []Instance) ([]Instance, error) {
		if slices.ContainsFunc(list, func(o Instance) bool { return o.URL == in.URL && o.ID != in.ID }) {
			return nil, inputError("Another instance already uses this address.")
		}
		if isNew {
			return append(list, in), nil
		}
		i := slices.IndexFunc(list, func(o Instance) bool { return o.ID == in.ID })
		if i < 0 {
			return nil, errGone
		}
		list[i] = in
		return list, nil
	})
}

func (s *Server) remove(ctx context.Context, id string) error {
	return s.update(ctx, func(list []Instance) ([]Instance, error) {
		return slices.DeleteFunc(list, func(o Instance) bool { return o.ID == id }), nil
	})
}

// view is an instance as the page sees it: never with its key.
type view struct {
	ID    string       `json:"id"`
	Kind  clients.Kind `json:"kind"`
	Name  string       `json:"name"`
	URL   string       `json:"url"`
	Error string       `json:"error,omitempty"`
}

// Handle serves the page and its JSON calls. Silo only lets administrators
// reach these routes; the role is checked again here.
func (s *Server) Handle(ctx context.Context, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if httproute.Header(req, "X-Silo-User-Role") != "admin" {
		return fail(http.StatusForbidden, "Administrators only."), nil
	}
	// A JSON content type keeps other sites from posting a form here.
	if req.GetMethod() == http.MethodPost && !strings.HasPrefix(httproute.Header(req, "Content-Type"), "application/json") {
		return fail(http.StatusUnsupportedMediaType, "JSON only."), nil
	}
	switch req.GetMethod() + " " + req.GetPath() {
	case "GET /instances":
		return file("instances.html", "text/html; charset=utf-8"), nil
	case "GET /instances.js":
		return file("instances.js", "text/javascript; charset=utf-8"), nil
	case "GET /instances.css":
		return file("instances.css", "text/css; charset=utf-8"), nil
	case "GET /api/instances":
		return s.answer(ctx, nil), nil
	case "POST /api/instances/save":
		var in Instance
		if json.Unmarshal(req.GetBody(), &in) != nil {
			return fail(http.StatusBadRequest, "Invalid request."), nil
		}
		return s.answer(ctx, s.save(ctx, in)), nil
	case "POST /api/instances/test":
		var in Instance
		if json.Unmarshal(req.GetBody(), &in) != nil {
			return fail(http.StatusBadRequest, "Invalid request."), nil
		}
		if err := s.verify(ctx, &in); err != nil {
			return failure(err), nil
		}
		return reply(http.StatusOK, map[string]bool{"ok": true}), nil
	case "GET /api/held":
		return reply(http.StatusOK, map[string]any{"held": s.heldViews()}), nil
	case "POST /api/held/resume":
		var in struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(req.GetBody(), &in) != nil || in.ID == "" {
			return fail(http.StatusBadRequest, "Invalid request."), nil
		}
		ctx, cancel := context.WithTimeout(ctx, resumeTimeout)
		defer cancel()
		if err := s.resume(ctx, in.ID); err != nil {
			return failure(err), nil
		}
		return reply(http.StatusOK, map[string]any{"held": s.heldViews()}), nil
	case "POST /api/instances/remove":
		var in struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(req.GetBody(), &in) != nil || in.ID == "" {
			return fail(http.StatusBadRequest, "Invalid request."), nil
		}
		return s.answer(ctx, s.remove(ctx, in.ID)), nil
	}
	return fail(http.StatusNotFound, "Not found."), nil
}

// heldView is a guard.Held as the page sees it.
type heldView struct {
	ID       string        `json:"id"`
	Outcome  guard.Outcome `json:"outcome"`
	Title    string        `json:"title"`
	Watching []string      `json:"watching"`
	Playing  bool          `json:"playing"`
	// Seconds is the rest of the wait, so the browser's clock doesn't matter.
	Seconds int `json:"seconds"`
}

func (s *Server) heldViews() []heldView {
	views := []heldView{}
	for _, h := range s.held() {
		views = append(views, heldView{h.Key, h.Outcome, h.Title, h.Watching, h.Playing, max(0, int(time.Until(h.Until).Seconds()))})
	}
	return views
}

// failure tells apart what the administrator can correct and what broke.
func failure(err error) *pluginv1.HandleHTTPResponse {
	var input inputError
	if errors.As(err, &input) {
		return fail(http.StatusUnprocessableEntity, input.Error())
	}
	return fail(http.StatusBadGateway, err.Error())
}

// answer reports err, or the list with each instance's connection state.
func (s *Server) answer(ctx context.Context, err error) *pluginv1.HandleHTTPResponse {
	var list []Instance
	if err == nil {
		list, err = s.List(ctx)
	}
	if err != nil {
		return failure(err)
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	views := make([]view, len(list))
	var wg sync.WaitGroup
	for i, in := range list {
		wg.Go(func() {
			views[i] = view{ID: in.ID, Kind: in.Kind, Name: in.Name, URL: in.URL}
			if err := in.Client().Check(ctx); err != nil {
				views[i].Error = err.Error()
			}
		})
	}
	wg.Wait()
	return reply(http.StatusOK, map[string]any{"instances": views})
}

func file(name, contentType string) *pluginv1.HandleHTTPResponse {
	data, err := webFiles.ReadFile("web/" + name)
	if err != nil {
		return fail(http.StatusNotFound, "Not found.")
	}
	return &pluginv1.HandleHTTPResponse{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": contentType, "Cache-Control": "no-cache"},
		Body:       data,
	}
}

func reply(status int, v any) *pluginv1.HandleHTTPResponse {
	data, err := json.Marshal(v)
	if err != nil {
		return fail(http.StatusInternalServerError, "Internal error.")
	}
	return &pluginv1.HandleHTTPResponse{
		StatusCode: int32(status),
		Headers:    map[string]string{"Content-Type": "application/json", "Cache-Control": "no-store"},
		Body:       data,
	}
}

func fail(status int, message string) *pluginv1.HandleHTTPResponse {
	return reply(status, map[string]string{"error": message})
}
