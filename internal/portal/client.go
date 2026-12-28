package portal

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const summaryRoute = "/v0/management/public/usage/summary"

type Client struct {
	base string
	http *http.Client
}

func BaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return "", errors.New("use an HTTP or HTTPS portal URL without credentials, query, or fragment")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	for _, suffix := range []string{"/manage/apikey-lookup", "/manage"} {
		if strings.HasSuffix(u.Path, suffix) {
			u.Path = strings.TrimSuffix(u.Path, suffix)
			break
		}
	}
	return u.String(), nil
}

func New(raw string) (*Client, error) {
	base, err := BaseURL(raw)
	if err != nil {
		return nil, err
	}
	return &Client{base: base, http: &http.Client{
		Timeout:       25 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (c *Client) GatewayURL() string { return c.base + "/v1/" }

type Failure struct {
	Status     int
	Code       string
	RetryAfter time.Duration
}

func (e *Failure) Error() string {
	return fmt.Sprintf("portal request failed (HTTP %d, %s)", e.Status, e.Code)
}

var safeCodes = map[string]bool{
	"invalid_credentials": true, "account_disabled": true, "account_locked": true,
	"must_change_password": true, "session_expired": true, "session_revoked": true,
	"login_cooldown": true, "rate_limited": true,
}

func retryDelay(value string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseInt(value, 10, 32); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if until, err := http.ParseTime(value); err == nil && until.After(now) {
		return until.Sub(now)
	}
	return 0
}

func (c *Client) request(ctx context.Context, method, path, token string, payload, out any) error {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return errors.New("could not encode portal request")
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return errors.New("invalid portal request")
	}
	req.Header.Set("User-Agent", "cliagent/1")
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("portal connection failed")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var failure struct{ Error struct{ Code string } }
		_ = json.NewDecoder(io.LimitReader(res.Body, 16<<10)).Decode(&failure)
		code := failure.Error.Code
		if !safeCodes[code] {
			code = "request_failed"
			if res.StatusCode == 404 || res.StatusCode == 405 || res.StatusCode >= 300 && res.StatusCode < 400 {
				code = "endpoint_unavailable"
			}
		}
		return &Failure{res.StatusCode, code, retryDelay(res.Header.Get("Retry-After"), time.Now())}
	}
	const maxResponse = 8 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse || json.Unmarshal(data, out) != nil {
		return errors.New("invalid or unsupported portal response")
	}
	return nil
}

type Windows struct {
	FiveHour float64 `json:"5h"`
	Day      float64 `json:"day"`
	Week     float64 `json:"week"`
	Month    float64 `json:"month"`
	Lifetime float64 `json:"lifetime"`
}

type Matrix struct {
	Cost     Windows `json:"cost"`
	Requests Windows `json:"requests"`
	Tokens   Windows `json:"tokens"`
}

type Rule struct {
	ID     string `json:"id"`
	Limits Matrix `json:"limits"`
}

type RuleUsage struct {
	ID   string `json:"id"`
	Used Matrix `json:"used"`
}

type Usage struct {
	Total            *Matrix     `json:"total"`
	Rules            []RuleUsage `json:"rules"`
	FiveHourResetsAt *time.Time  `json:"five-hour-resets-at"`
}

type Account struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	MustChange bool   `json:"must_change_password"`
	Rules      []Rule `json:"model-rules"`
	Usage      *Usage `json:"quota-usage"`
}

type Session struct {
	Access         string    `json:"access_token"`
	Refresh        string    `json:"refresh_token"`
	Expires        time.Time `json:"expires_at"`
	RefreshExpires time.Time `json:"refresh_expires_at"`
	User           Account   `json:"user"`
	MustChange     bool      `json:"must_change_password"`
}

func (s Session) validate() error {
	if s.MustChange || s.User.MustChange {
		return errors.New("change your password in the CLIRelay portal before setup")
	}
	if !validToken(s.Access) || !validToken(s.Refresh) || s.User.ID == "" ||
		s.Expires.IsZero() || s.RefreshExpires.IsZero() {
		return errors.New("unsupported portal session response")
	}
	return nil
}

func validToken(token string) bool {
	if token == "" {
		return false
	}
	for _, ch := range token {
		if ch <= ' ' || ch >= 127 {
			return false
		}
	}
	return true
}

func (c *Client) Login(ctx context.Context, username, password string) (Session, error) {
	var session Session
	err := c.request(ctx, "POST", "/v0/portal/auth/login", "", map[string]string{"username": username, "password": password}, &session)
	if err == nil {
		err = session.validate()
	}
	return session, err
}

func (c *Client) Refresh(ctx context.Context, token string) (Session, error) {
	var session Session
	err := c.request(ctx, "POST", "/v0/portal/auth/refresh", "", map[string]string{"refresh_token": token}, &session)
	if err == nil {
		err = session.validate()
	}
	return session, err
}

func (c *Client) Account(ctx context.Context, token string) (Account, error) {
	var response struct{ User Account }
	err := c.request(ctx, "GET", "/v0/portal/auth/me", token, nil, &response)
	if err == nil && response.User.ID == "" {
		err = errors.New("unsupported portal account response")
	}
	return response.User, err
}

type Key struct {
	ID       string     `json:"id"`
	Default  bool       `json:"is_default"`
	Disabled bool       `json:"disabled"`
	Expires  *time.Time `json:"expires_at"`
	Limits   *Matrix    `json:"quota-limits"`
	Rules    []Rule     `json:"model-rules"`
	Usage    *Usage     `json:"quota-usage"`
	Periods  []Period   `json:"period-spending"`
}

func (k Key) Active(now time.Time) bool {
	return k.ID != "" && !k.Disabled && (k.Expires == nil || now.Before(*k.Expires))
}

func (c *Client) Keys(ctx context.Context, token string) ([]Key, error) {
	var response struct{ Items *[]Key }
	err := c.request(ctx, "GET", "/v0/portal/api-keys", token, nil, &response)
	if err != nil {
		return nil, err
	}
	if response.Items == nil {
		return nil, errors.New("unsupported portal key listing")
	}
	return *response.Items, nil
}

func (c *Client) Secret(ctx context.Context, token, id string) (string, error) {
	var response struct{ Key, ID string }
	err := c.request(ctx, "GET", "/v0/portal/api-keys/"+url.PathEscape(id)+"/secret", token, nil, &response)
	if err != nil {
		return "", err
	}
	if response.ID != id || !validToken(response.Key) {
		return "", errors.New("unsupported portal key response")
	}
	return response.Key, nil
}

type Period struct {
	Window string     `json:"period"`
	Limit  float64    `json:"limit"`
	Used   float64    `json:"used"`
	Reset  *time.Time `json:"resets_at"`
}

type Scope struct {
	Scope   string   `json:"scope"`
	Limits  *Matrix  `json:"quota-limits"`
	Usage   *Usage   `json:"quota-usage"`
	Periods []Period `json:"period-spending"`
}

type Legacy struct {
	DailyLimit    *float64 `json:"daily-limit"`
	DailyUsed     *float64 `json:"daily-used"`
	TotalLimit    *float64 `json:"total-quota"`
	TotalUsed     *float64 `json:"total-used"`
	DailyCost     *float64 `json:"daily-spending-limit"`
	DailyCostUsed *float64 `json:"daily-spending-used"`
	TotalCost     *float64 `json:"spending-limit"`
	TotalCostUsed *float64 `json:"spending-used"`
}

type Summary struct {
	Found  *bool   `json:"found"`
	Scopes []Scope `json:"quota-scopes"`
	Legacy *Legacy `json:"limits"`
}

func (c *Client) Summary(ctx context.Context, token string) (Summary, error) {
	var result Summary
	err := c.request(ctx, "POST", summaryRoute, token, struct{}{}, &result)
	if err == nil && (result.Found == nil || !*result.Found) {
		err = errors.New("portal did not confirm account quota")
	}
	return result, err
}

func (c *Client) Models(ctx context.Context, key string) ([]string, error) {
	type model struct {
		ID      string
		Created int64
	}
	var response struct{ Data []model }
	err := c.request(ctx, "GET", "/v1/models", key, nil, &response)
	if err != nil {
		return nil, err
	}
	// CLIRelay returns OpenAI model objects. Creation times can be absent or
	// identical for all aliases, so compare version numbers within model IDs.
	slices.SortStableFunc(response.Data, func(a, b model) int {
		if a.Created != b.Created {
			return cmp.Compare(b.Created, a.Created)
		}
		return compareVersions(a.ID, b.ID)
	})
	models := make([]string, 0, len(response.Data))
	for _, model := range response.Data {
		if model.ID != "" && !strings.ContainsAny(model.ID, "\r\n\x00") {
			models = append(models, model.ID)
		}
	}
	if len(models) == 0 {
		return nil, errors.New("gateway returned no models for the selected key")
	}
	return models, nil
}

// compareVersions keeps the gateway order for ties. Compare numeric sections
// as digit strings so that 6.10 sorts ahead of 6.9 and large IDs cannot overflow.
func compareVersions(a, b string) int {
	next := func(id string) (string, string) {
		for len(id) > 0 && (id[0] < '0' || id[0] > '9') {
			id = id[1:]
		}
		i := 0
		for i < len(id) && id[i] >= '0' && id[i] <= '9' {
			i++
		}
		return strings.TrimLeft(id[:i], "0"), id[i:]
	}
	for a != "" || b != "" {
		var x, y string
		x, a = next(a)
		y, b = next(b)
		if len(x) != len(y) {
			return len(y) - len(x)
		}
		if x != y {
			return strings.Compare(y, x)
		}
	}
	return 0
}
