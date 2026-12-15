package ethol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

var ErrUnauthorized = errors.New("unauthorized: session expired")

// RetryUnauthorized executes fn and, if it returns ErrUnauthorized, calls refresh
// and retries fn once. If refresh fails, refresh's error is returned.
func RetryUnauthorized[T any](ctx context.Context, refresh func(context.Context) error, fn func() (T, error)) (T, error) {
	res, err := fn()
	if errors.Is(err, ErrUnauthorized) && refresh != nil {
		if reErr := refresh(ctx); reErr != nil {
			return res, reErr
		}
		return fn()
	}
	return res, err
}

type UserInfo struct {
	Nomor  int    `json:"nomor"`
	Nama   string `json:"nama"`
	NipNrp string `json:"nipnrp"`
}

type AuthManager struct {
	mu        sync.Mutex
	refreshMu sync.Mutex
	client    *http.Client
	baseURL   string
	username  string
	password  string
	user      *UserInfo
	lastLogin time.Time
}

func NewAuthManager(client *http.Client, baseURL, username, password string) *AuthManager {
	if baseURL == "" {
		baseURL = "https://ethol.pens.ac.id"
	}
	return &AuthManager{
		client:   client,
		baseURL:  strings.TrimRight(baseURL, "/"),
		username: username,
		password: password,
	}
}

func (a *AuthManager) User() *UserInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.user == nil {
		return nil
	}
	u := *a.user
	return &u
}

func (a *AuthManager) Login(ctx context.Context) (*UserInfo, error) {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	return a.loginLocked(ctx)
}

func (a *AuthManager) loginLocked(ctx context.Context) (*UserInfo, error) {
	slog.Info("Starting CAS SSO authentication")

	if err := a.resetSessionLocked(); err != nil {
		return nil, err
	}

	// 1. GET cas-redirect
	redirURL := a.baseURL + "/api/auth/cas-redirect"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, redirURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create redirect req: %w", err)
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch cas redirect: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cas redirect failed: HTTP %d (%s)", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	devLog("CAS redirect success", "url", resp.Request.URL.String())

	// 2. Stream-parse CAS form id="fm1"
	actionRel, formValues, err := extractCASForm(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("parse cas login form: %w", err)
	}
	devLog("CAS form parsed", "action", actionRel, "field_count", len(formValues))

	postURL, err := resp.Request.URL.Parse(actionRel)
	if err != nil {
		return nil, fmt.Errorf("resolve action url: %w", err)
	}

	// Fill form fields
	formValues.Set("username", a.username)
	formValues.Set("password", a.password)
	formValues.Set("_eventId", "submit")
	formValues.Set("submit", "LOGIN")

	// 3. POST credentials
	postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, postURL.String(), strings.NewReader(formValues.Encode()))
	if err != nil {
		return nil, fmt.Errorf("create cas post req: %w", err)
	}
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	postResp, err := a.client.Do(postReq)
	if err != nil {
		return nil, fmt.Errorf("post cas credentials: %w", err)
	}
	defer postResp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(postResp.Body, 4096))

	if postResp.StatusCode >= http.StatusBadRequest {
		return nil, fmt.Errorf("cas submit failed: HTTP %d (%s)", postResp.StatusCode, http.StatusText(postResp.StatusCode))
	}
	devLog("CAS credentials submitted", "status", postResp.StatusCode)

	// 4. Validate token
	valURL := a.baseURL + "/api/auth/validasi-token"
	valReq, err := http.NewRequestWithContext(ctx, http.MethodGet, valURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create validate token req: %w", err)
	}

	valResp, err := a.client.Do(valReq)
	if err != nil {
		return nil, fmt.Errorf("validate token request: %w", err)
	}
	defer valResp.Body.Close()

	if valResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("token validation failed: HTTP %d", valResp.StatusCode)
	}

	var user UserInfo
	if err := json.NewDecoder(valResp.Body).Decode(&user); err != nil {
		return nil, fmt.Errorf("decode user info: %w", err)
	}
	devLog("CAS token validated", "nrp", user.NipNrp, "nama", user.Nama)

	a.mu.Lock()
	a.user = &user
	a.lastLogin = time.Now()
	a.mu.Unlock()

	slog.Info("Authentication successful", "name", user.Nama, "nrp", user.NipNrp, "nomor", user.Nomor)
	return &user, nil
}

type cookieResetter interface {
	Reset() error
}

// Relogin forces re-authentication with CAS SSO, resetting session cookies and user info.
// ponytail: fresh memory cookiejar replaces active session. upgrade path: persist cookies to disk if daemon restarts need session reuse.
func (a *AuthManager) Relogin(ctx context.Context) (*UserInfo, error) {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	return a.loginLocked(ctx)
}

func (a *AuthManager) resetSessionLocked() error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.client != nil && a.client.Jar != nil {
		if cr, ok := a.client.Jar.(cookieResetter); ok {
			if err := cr.Reset(); err != nil {
				return fmt.Errorf("reset cookie jar: %w", err)
			}
		} else {
			jar, err := cookiejar.New(nil)
			if err != nil {
				return fmt.Errorf("reset cookie jar: %w", err)
			}
			a.client.Jar = jar
		}
	}
	a.user = nil
	a.lastLogin = time.Time{}
	return nil
}

func (a *AuthManager) EnsureSession(ctx context.Context) error {
	start := time.Now()
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()

	a.mu.Lock()
	hasUser := a.user != nil
	last := a.lastLogin
	a.mu.Unlock()

	if hasUser && last.After(start) {
		return nil
	}

	if !hasUser {
		_, err := a.loginLocked(ctx)
		return err
	}

	refreshURL := a.baseURL + "/api/auth/refresh"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, refreshURL, nil)
	if err != nil {
		return fmt.Errorf("create refresh req: %w", err)
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("refresh session: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode == http.StatusOK {
		devLog("Session refresh success", "status", resp.StatusCode)
		a.mu.Lock()
		a.lastLogin = time.Now()
		a.mu.Unlock()
		return nil
	}
	devLog("Session refresh returned non-200", "status", resp.StatusCode)

	if resp.StatusCode >= http.StatusInternalServerError {
		return fmt.Errorf("refresh session failed: HTTP %d (%s)", resp.StatusCode, http.StatusText(resp.StatusCode))
	}

	// 4xx: session expired or invalid, re-authenticate via full login
	_, err = a.loginLocked(ctx)
	return err
}

func extractCASForm(r io.Reader) (string, url.Values, error) {
	z := html.NewTokenizer(r)
	var (
		inForm bool
		action string
		values = make(url.Values)
	)

	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			if err := z.Err(); errors.Is(err, io.EOF) {
				if !inForm || (action == "" && len(values) == 0) {
					return "", nil, errors.New("CAS form fm1 not found")
				}
				return action, values, nil
			}
			return "", nil, z.Err()

		case html.StartTagToken, html.SelfClosingTagToken:
			tagName, _ := z.TagName()
			if !inForm && bytes.Equal(tagName, []byte("form")) {
				var isFM1 bool
				var formAction string
				for {
					key, val, more := z.TagAttr()
					if (bytes.EqualFold(key, []byte("id")) || bytes.EqualFold(key, []byte("name"))) && bytes.Equal(val, []byte("fm1")) {
						isFM1 = true
					}
					if bytes.EqualFold(key, []byte("action")) {
						formAction = string(val)
					}
					if !more {
						break
					}
				}
				if isFM1 {
					inForm = true
					action = formAction
				}
			} else if inForm && bytes.Equal(tagName, []byte("input")) {
				var name, val string
				for {
					key, value, more := z.TagAttr()
					if bytes.EqualFold(key, []byte("name")) {
						name = string(value)
					}
					if bytes.EqualFold(key, []byte("value")) {
						val = string(value)
					}
					if !more {
						break
					}
				}
				if name != "" {
					values.Set(name, val)
				}
			}

		case html.EndTagToken:
			tagName, _ := z.TagName()
			if inForm && bytes.Equal(tagName, []byte("form")) {
				return action, values, nil
			}
		}
	}
}
