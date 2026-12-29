package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/localapi"
	"github.com/fmotalleb/clirelay-companion/internal/platform"
	"github.com/fmotalleb/clirelay-companion/internal/portal"
	"github.com/fmotalleb/clirelay-companion/internal/quota"
	"github.com/fmotalleb/clirelay-companion/internal/vault"
)

const pollInterval = 5 * time.Minute

func (a application) daemon(ctx context.Context, background bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	release, err := vault.DaemonLock(a.dir)
	if err != nil {
		return err
	}
	defer release()
	gate, err := vault.EditLock(ctx, a.dir)
	if err != nil {
		return err
	}
	unlock, err := vault.Lock(a.dir)
	gate()
	if err != nil {
		return err
	}
	defer func() { unlock() }()
	log := slog.New(slog.NewTextHandler(a.err, nil))
	if background {
		platform.DetachConsole()
		path := filepath.Join(a.dir, "daemon.log")
		if info, err := os.Stat(path); err == nil && info.Size() > 4<<20 {
			_ = os.Rename(path, path+".1")
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer file.Close()
		log = slog.New(slog.NewTextHandler(file, nil))
	}
	store, data, err := a.open(!background)
	if err != nil {
		log.Error("could not open vault", "error", err)
		return err
	}
	defer func() { store.Close() }()
	closeWindow := platform.SessionShutdown(cancel)
	defer closeWindow()
	api := &localapi.API{Pause: make(chan struct{}, 1)}
	started := time.Now().UTC()
	var server *http.Server
	var port int
	var retryAt time.Time
	// Run once per daemon lifetime, outside the configuration reload loop.
	if a.startupCheck != nil {
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.startupCheck(ctx, log)
		}()
		defer func() {
			cancel()
			<-done
		}()
	}
	defer func() {
		if server != nil {
			stopServer(server, log)
		}
		log.Info("daemon stopped")
	}()
	for ctx.Err() == nil {
		client, err := portal.New(data.Config.Portal)
		if err != nil {
			return err
		}
		m := monitor{
			client: client, store: store, data: data, api: api, log: log,
			view: localapi.View{
				Status:  localapi.Status{State: "starting", Monitoring: data.Config.Monitor, Threshold: data.Config.Threshold, StartedAt: started},
				Account: localapi.Account{Username: data.Config.Username, Portal: data.Config.Portal, KeyID: data.Config.KeyID},
			},
		}
		m.publish(true, "", "")
		if port != data.Config.Port {
			next := api.Server(data.Config.Port, data.Token, cancel)
			listener, err := net.Listen("tcp4", next.Addr)
			if err != nil {
				if server == nil {
					return fmt.Errorf("could not bind daemon to %s: %w", next.Addr, err)
				}
				log.Error("could not change daemon port, keeping current listener", "error", err)
				data.Config.Port = port
				if err := store.Save(data); err != nil {
					return err
				}
			} else {
				go func() {
					if err := next.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
						log.Error("daemon HTTP server failed", "error", err)
						cancel()
					}
				}()
				if server != nil {
					stopServer(server, log)
				}
				server, port = next, data.Config.Port
				log.Info("daemon listening", "address", server.Addr)
			}
		}
		err = m.run(ctx, retryAt)
		if ctx.Err() != nil {
			return nil
		}
		if !errors.Is(err, errPause) {
			log.Error("daemon failed", "error", err)
			return err
		}
		if m.view.Status.State == "retrying" && m.view.Status.NextPollAt != nil {
			retryAt = *m.view.Status.NextPollAt
		} else {
			retryAt = time.Time{}
		}
		m.publish(true, "configuring", "")
		unlock()
		// The editor holds edit.lock until all its changes are on disk. The
		// OS also releases it if an interactive command is interrupted.
		gate, err := vault.EditLock(ctx, a.dir)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		relock, err := vault.Lock(a.dir)
		gate()
		if err != nil {
			return err
		}
		unlock = relock
		previous := data
		data, err = store.Reload()
		if errors.Is(err, vault.ErrPassphrase) {
			if background {
				log.Info("vault now requires a passphrase, stopping background monitoring")
				return nil
			}
			store.Close()
			reopened, current, unlockErr := a.open(true)
			if unlockErr != nil {
				return unlockErr
			}
			store, data, err = reopened, current, nil
		}
		if err != nil {
			log.Error("could not reload vault", "error", err)
			return err
		}
		if previous.Config.Portal != data.Config.Portal || previous.Session.User.ID != data.Session.User.ID {
			retryAt = time.Time{}
		}
	}
	return nil
}

var errPause = errors.New("pause for configuration")

func stopServer(server *http.Server, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		log.Error("closing daemon listener", "error", err)
		_ = server.Close()
	}
}

type monitor struct {
	client *portal.Client
	store  *vault.Store
	data   *vault.Data
	api    *localapi.API
	log    *slog.Logger
	view   localapi.View
}

func (m *monitor) publish(stale bool, state, message string) {
	if state != "" {
		m.view.Status.State = state
	}
	m.view.Status.Error = message
	m.view.Snapshot = m.data.Quota.Snapshot
	m.view.Stale = stale
	m.view.Events = m.data.Quota.Events
	m.api.Publish(m.view)
}

func (m *monitor) run(ctx context.Context, retryAt time.Time) error {
	if !m.data.Config.Monitor {
		m.publish(true, "monitoring_disabled", "")
		return m.sleep(ctx, nil)
	}
	if m.data.Reauth {
		m.publish(true, "reauth_required", portal.ErrReauthenticate.Error())
		return m.sleep(ctx, nil)
	}
	if delay := time.Until(retryAt); delay > 0 {
		m.view.Status.NextPollAt = &retryAt
		m.publish(true, "retrying", "Waiting for the scheduled retry")
		if err := m.sleep(ctx, time.After(delay)); err != nil {
			return err
		}
	}
	var failures int
	for {
		err := m.poll(ctx)
		if ctx.Err() != nil {
			return nil
		}
		switch {
		case errors.Is(err, portal.ErrReauthenticate):
			m.data.Reauth = true
			m.data.Quota.Record(quota.Event{At: time.Now().UTC(), Kind: "reauth_required"})
			if err := m.store.Save(m.data); err != nil {
				return fmt.Errorf("save daemon state: %w", err)
			}
			m.log.Warn("portal session requires setup")
			m.publish(true, "reauth_required", portal.ErrReauthenticate.Error())
			return m.sleep(ctx, nil)
		case errors.Is(err, errSave):
			return err
		case err != nil:
			failures++
			delay := backoff(failures, err)
			m.schedule(delay)
			m.log.Warn("quota poll failed", "error", err, "retry_in", delay)
			m.publish(true, "retrying", err.Error())
			if err := m.sleep(ctx, time.After(delay)); err != nil {
				return err
			}
		default:
			failures = 0
			m.schedule(pollInterval)
			m.publish(false, "ready", "")
			if err := m.sleep(ctx, time.After(pollInterval)); err != nil {
				return err
			}
		}
	}
}

func (m *monitor) sleep(ctx context.Context, tick <-chan time.Time) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.api.Pause:
		return errPause
	case <-tick:
		return nil
	}
}

func (m *monitor) schedule(delay time.Duration) {
	next := time.Now().Add(delay).UTC()
	m.view.Status.NextPollAt = &next
}

var errSave = errors.New("could not persist daemon state")

func (m *monitor) poll(ctx context.Context) error {
	var summary portal.Summary
	var account portal.Account
	var selected *portal.Key
	err := m.client.Authenticated(ctx, &m.data.Session, func(next portal.Session) error {
		m.data.Session = next
		if err := m.store.Save(m.data); err != nil {
			return errSave
		}
		return nil
	}, func(token string) error {
		var err error
		summary, err = m.client.Summary(ctx, token)
		if err != nil {
			return err
		}
		account, err = m.client.Account(ctx, token)
		if err != nil {
			return err
		}
		if account.ID != m.data.Session.User.ID {
			return portal.ErrReauthenticate
		}
		if m.data.Config.KeyID == "" {
			return nil
		}
		keys, err := m.client.Keys(ctx, token)
		if err != nil {
			return err
		}
		selected = nil
		for _, key := range keys {
			if key.ID == m.data.Config.KeyID && key.Active(time.Now()) {
				selected = &key
				break
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	snapshot := quota.Snapshot{
		At: time.Now().UTC(), Buckets: quota.Buckets(summary, account, selected),
		KeyUnavailable: m.data.Config.KeyID != "" && selected == nil,
	}
	alerts := m.data.Quota.Observe(snapshot, m.data.Config.Threshold)
	if err := m.store.Save(m.data); err != nil {
		return errSave
	}
	for _, event := range alerts {
		if ctx.Err() != nil {
			break
		}
		b := event.Bucket
		body := fmt.Sprintf("%s %s quota (%s) has %.1f%% remaining.", b.Scope, b.Metric, b.Window, b.RemainingPercent)
		notifyCtx, cancel := context.WithTimeout(ctx, platform.NotifyTimeout())
		err := platform.Notify(notifyCtx, "CLIRelay quota is low", body)
		cancel()
		if err != nil {
			m.log.Warn("desktop notification unavailable")
			m.data.Quota.Record(quota.Event{At: time.Now().UTC(), Kind: "notification_unavailable", Bucket: b})
			if err := m.store.Save(m.data); err != nil {
				return errSave
			}
		}
	}
	return nil
}

func backoff(failures int, err error) time.Duration {
	delay := min(30*time.Second*(1<<min(failures-1, 6)), 30*time.Minute)
	delay = delay*3/4 + time.Duration(rand.Int64N(int64(delay/4)+1))
	var failure *portal.Failure
	if errors.As(err, &failure) {
		delay = max(delay, failure.RetryAfter)
	}
	return delay
}

func wait(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
