package localapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/quota"
)

type Status struct {
	State      string     `json:"state"`
	Monitoring bool       `json:"monitoring"`
	Threshold  float64    `json:"threshold_percent"`
	StartedAt  time.Time  `json:"started_at"`
	NextPollAt *time.Time `json:"next_poll_at,omitempty"`
	Error      string     `json:"error,omitempty"`
}

type Account struct {
	Username string `json:"username"`
	Portal   string `json:"portal"`
	KeyID    string `json:"key_id,omitempty"`
}

type Quota struct {
	quota.Snapshot
	Stale bool `json:"stale"`
}

type View struct {
	Status   Status
	Account  Account
	Snapshot *quota.Snapshot
	Stale    bool
	Events   []quota.Event
}

type API struct {
	Pause chan struct{}
	lock  sync.RWMutex
	view  View
}

func (a *API) Publish(view View) {
	view.Events = append([]quota.Event{}, view.Events...)
	a.lock.Lock()
	defer a.lock.Unlock()
	a.view = view
}

func (a *API) Server(port int, token string, stop func()) *http.Server {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	return &http.Server{
		Addr: addr, Handler: a.handler(addr, token, stop), ReadHeaderTimeout: 4 * time.Second,
		ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second,
		MaxHeaderBytes: 16 << 10,
	}
}

func (a *API) handler(addr, token string, stop func()) http.Handler {
	expected := sha256.Sum256([]byte(token))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/status", func(w http.ResponseWriter, _ *http.Request) {
		a.lock.RLock()
		defer a.lock.RUnlock()
		reply(w, http.StatusOK, a.view.Status)
	})
	mux.HandleFunc("GET /api/v1/account", func(w http.ResponseWriter, _ *http.Request) {
		a.lock.RLock()
		defer a.lock.RUnlock()
		reply(w, http.StatusOK, a.view.Account)
	})
	mux.HandleFunc("GET /api/v1/quota", func(w http.ResponseWriter, _ *http.Request) {
		a.lock.RLock()
		defer a.lock.RUnlock()
		if a.view.Snapshot == nil {
			reply(w, http.StatusServiceUnavailable, map[string]string{"error": "quota_unavailable"})
			return
		}
		reply(w, http.StatusOK, Quota{Snapshot: *a.view.Snapshot, Stale: a.view.Stale})
	})
	mux.HandleFunc("GET /api/v1/events", func(w http.ResponseWriter, _ *http.Request) {
		a.lock.RLock()
		defer a.lock.RUnlock()
		reply(w, http.StatusOK, a.view.Events)
	})
	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	if a.Pause != nil {
		mux.HandleFunc("POST /api/v1/control/pause", func(w http.ResponseWriter, r *http.Request) {
			select {
			case a.Pause <- struct{}{}:
				reply(w, http.StatusAccepted, map[string]string{"status": "pausing"})
			default:
				reply(w, http.StatusConflict, map[string]string{"error": "already_pausing"})
			}
		})
	}
	mux.HandleFunc("POST /api/v1/control/stop", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusAccepted, map[string]string{"status": "stopping"})
		stop()
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Host != addr || r.Header.Get("Origin") != "" ||
			r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			reply(w, http.StatusForbidden, map[string]string{"error": "loopback_request_required"})
			return
		}
		auth := r.Header.Get("Authorization")
		provided := sha256.Sum256([]byte(strings.TrimPrefix(auth, "Bearer ")))
		if !strings.HasPrefix(auth, "Bearer ") || len(r.Header.Values("Authorization")) != 1 ||
			subtle.ConstantTimeCompare(expected[:], provided[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			reply(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

type Client struct {
	base, token string
	client      *http.Client
}

func New(port int, token string) Client {
	return Client{
		base: "http://127.0.0.1:" + strconv.Itoa(port) + "/api/v1/", token: token,
		client: &http.Client{
			Timeout: 5 * time.Second, Transport: &http.Transport{},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

var ErrUnreachable = errors.New("daemon is unreachable; start it with cliagent daemon or cliagent service start")
var ErrQuotaUnavailable = errors.New("quota unavailable; inspect cliagent status")

func (c Client) call(ctx context.Context, method, endpoint string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+endpoint, nil)
	if err != nil {
		return errors.New("invalid local API request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnreachable
	}
	defer res.Body.Close()
	if res.StatusCode == 404 && endpoint == "control/pause" {
		return ErrLegacyDaemon
	}
	if res.StatusCode == 503 && endpoint == "quota" {
		return ErrQuotaUnavailable
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("daemon returned HTTP %d", res.StatusCode)
	}
	if out == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil || json.Unmarshal(data, out) != nil {
		return errors.New("invalid daemon response")
	}
	return nil
}

func (c Client) Status(ctx context.Context) (Status, error) {
	var response Status
	err := c.call(ctx, "GET", "status", &response)
	return response, err
}
func (c Client) Quota(ctx context.Context) (Quota, error) {
	var response Quota
	err := c.call(ctx, "GET", "quota", &response)
	return response, err
}
func (c Client) Events(ctx context.Context) ([]quota.Event, error) {
	var response []quota.Event
	err := c.call(ctx, "GET", "events", &response)
	return response, err
}
func (c Client) Stop(ctx context.Context) error { return c.call(ctx, "POST", "control/stop", nil) }

var ErrLegacyDaemon = errors.New("running daemon predates live configuration")

func (c Client) Pause(ctx context.Context) error { return c.call(ctx, "POST", "control/pause", nil) }
