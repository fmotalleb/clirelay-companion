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
	unlock, err := vault.Lock(a.dir)
	if err != nil {
		return err
	}
	defer unlock()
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
	defer store.Close()
	client, err := portal.New(data.Config.Portal)
	if err != nil {
		return err
	}
	closeWindow := platform.SessionShutdown(cancel)
	defer closeWindow()

	api := &localapi.API{}
	monitor := monitor{
		client: client, store: store, data: data, api: api, log: log,
		view: localapi.View{
			Status:  localapi.Status{State: "starting", Monitoring: data.Config.Monitor, Threshold: data.Config.Threshold, StartedAt: time.Now().UTC()},
			Account: localapi.Account{Username: data.Config.Username, Portal: data.Config.Portal, KeyID: data.Config.KeyID},
		},
	}
	monitor.publish(true, "", "")
	server := api.Server(data.Config.Port, data.Token, cancel)
	listener, err := net.Listen("tcp4", server.Addr)
	if err != nil {
		log.Error("daemon could not listen", "address", server.Addr, "error", err)
		return fmt.Errorf("could not bind daemon to %s: %w", server.Addr, err)
	}
	defer listener.Close()
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Serve(listener) }()
	pollDone := make(chan error, 1)
	go func() { pollDone <- monitor.run(ctx) }()
	log.Info("daemon listening", "address", server.Addr)
	var runErr error
	pollFinished := false
	select {
	case <-ctx.Done():
	case runErr = <-pollDone:
		pollFinished = true
	case runErr = <-serverDone:
		if errors.Is(runErr, http.ErrServerClosed) {
			runErr = nil
		}
	}
	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer shutdownCancel()
	shutdownErr := server.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		_ = server.Close()
	}
	if !pollFinished {
		<-pollDone
	}
	if runErr != nil {
		log.Error("daemon failed", "error", runErr)
	} else {
		log.Info("daemon stopped")
	}
	return errors.Join(runErr, shutdownErr)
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

func (m *monitor) run(ctx context.Context) error {
	if !m.data.Config.Monitor {
		m.publish(true, "monitoring_disabled", "")
		<-ctx.Done()
		return nil
	}
	if m.data.Reauth {
		m.publish(true, "reauth_required", portal.ErrReauthenticate.Error())
		<-ctx.Done()
		return nil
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
			<-ctx.Done()
			return nil
		case errors.Is(err, errSave):
			return err
		case err != nil:
			failures++
			delay := backoff(failures, err)
			m.schedule(delay)
			m.log.Warn("quota poll failed", "error", err, "retry_in", delay)
			m.publish(true, "retrying", err.Error())
			if !wait(ctx, delay) {
				return nil
			}
		default:
			failures = 0
			m.schedule(pollInterval)
			m.publish(false, "ready", "")
			if !wait(ctx, pollInterval) {
				return nil
			}
		}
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
