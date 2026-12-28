package portal

import (
	"context"
	"errors"
	"time"
)

var ErrReauthenticate = errors.New("portal session expired or was revoked; run cliagent setup again")

func (c *Client) Authenticated(ctx context.Context, current *Session, save func(Session) error, work func(string) error) error {
	refresh := func() error {
		if current.Refresh == "" || !time.Now().Before(current.RefreshExpires) {
			return ErrReauthenticate
		}
		next, err := c.Refresh(ctx, current.Refresh)
		var failure *Failure
		if errors.As(err, &failure) && (failure.Status == 401 || failure.Status == 403) {
			return ErrReauthenticate
		}
		if err != nil {
			return err
		}
		if next.User.ID != current.User.ID {
			return ErrReauthenticate
		}
		if err := save(next); err != nil {
			return err
		}
		*current = next
		return nil
	}
	refreshed := false
	if time.Until(current.Expires) < 30*time.Second {
		if err := refresh(); err != nil {
			return err
		}
		refreshed = true
	}
	err := work(current.Access)
	var failure *Failure
	if !errors.As(err, &failure) {
		return err
	}
	if failure.Status == 403 && (failure.Code == "must_change_password" || failure.Code == "account_disabled" || failure.Code == "account_locked") {
		return ErrReauthenticate
	}
	if failure.Status != 401 {
		return err
	}
	if refreshed {
		return ErrReauthenticate
	}
	if err := refresh(); err != nil {
		return err
	}
	err = work(current.Access)
	if errors.As(err, &failure) && failure.Status == 401 {
		return ErrReauthenticate
	}
	return err
}
