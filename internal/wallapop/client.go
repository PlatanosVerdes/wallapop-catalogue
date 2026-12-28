// Package wallapop uses the web app's private API: the official one is only for PRO sellers.
package wallapop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	DefaultBaseURL   = "https://api.wallapop.com"
	DefaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/152.0.0.0 Safari/537.36"
	// The web build number: the API ignores it, but a real request carries it.
	DefaultAppVersion = "826680"

	requestTimeout = 30 * time.Second

	// The first renewal may only pick up a token stored by somebody else, which can be spent too.
	maxRenewals = 2

	// A page of the inbox carries up to 900 messages.
	maxBody = 8 << 20
)

var (
	// ErrUnauthorized means a human has to import a new session.
	ErrUnauthorized  = errors.New("wallapop: session rejected")
	ErrAccessExpired = errors.New("wallapop: access token expired")
	// ErrForbidden is one call refused on a healthy session.
	ErrForbidden = errors.New("wallapop: not allowed")
	// ErrNotFound also covers what was already deleted.
	ErrNotFound = errors.New("wallapop: not found")
)

type Client struct {
	BaseURL string
	// WebURL is where sessions are renewed.
	WebURL string
	// PubNubURL is where chat messages are published.
	PubNubURL  string
	Scheme     SignScheme
	UserAgent  string
	AppVersion string
	// DeviceID is the session token's device_id claim, so it matches the browser.
	DeviceID string
	Session  TokenSource
	HTTP     *http.Client
	// Publisher keeps no connection open: net/http repeats a GET by itself when a reused one breaks,
	// and publishing is a GET, so the message would go out twice.
	Publisher *http.Client
}

func New(tokens TokenSource) *Client {
	return &Client{
		BaseURL:    DefaultBaseURL,
		WebURL:     DefaultWebURL,
		PubNubURL:  DefaultPubNubURL,
		Scheme:     SchemeNone,
		UserAgent:  DefaultUserAgent,
		AppVersion: DefaultAppVersion,
		Session:    tokens,
		HTTP:       &http.Client{Timeout: requestTimeout},
		Publisher: &http.Client{
			Timeout:   requestTimeout,
			Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, DisableKeepAlives: true},
		},
	}
}

type apiError struct {
	Status int
	Path   string
	Body   string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("wallapop: %s answered %d", e.Path, e.Status)
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}

func (e *apiError) Is(target error) bool {
	switch target {
	case ErrForbidden:
		return e.Status == http.StatusForbidden
	case ErrNotFound:
		return e.Status == http.StatusNotFound
	}
	return false
}

// deviceos is sent twice because the web app sends both spellings.
func (c *Client) setCommonHeaders(req *http.Request) {
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "es,en-US;q=0.9")
	req.Header.Set("User-Agent", c.UserAgent)
	req.Header.Set("Origin", "https://es.wallapop.com")
	req.Header.Set("Referer", "https://es.wallapop.com/")
	req.Header.Set("deviceos", "0")
	req.Header.Set("X-DeviceOS", "0")
	req.Header.Set("X-AppVersion", c.AppVersion)
	if c.DeviceID != "" {
		req.Header.Set("X-DeviceId", c.DeviceID)
	}
}

// do renews and retries on a spent access token, like the web app's interceptor.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) (http.Header, error) {
	var encoded []byte
	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encoding body for %s: %w", path, err)
		}
	}

	for renewals := 0; ; renewals++ {
		used := c.Session.AccessToken()
		header, err := c.attempt(ctx, method, path, query, encoded, used, out)
		if !errors.Is(err, ErrAccessExpired) {
			return header, err
		}
		if renewals == maxRenewals {
			return header, fmt.Errorf("%w: rejected right after a renewal", ErrUnauthorized)
		}
		if err := c.renew(ctx, used); err != nil {
			return header, err
		}
	}
}

func (c *Client) attempt(ctx context.Context, method, path string, query url.Values, body []byte, access string, out any) (http.Header, error) {
	var payload io.Reader
	if body != nil {
		payload = bytes.NewReader(body)
	}

	target := c.BaseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, payload)
	if err != nil {
		return nil, err
	}

	c.setCommonHeaders(req)
	req.Header.Set("Authorization", "Bearer "+access)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Scheme != SchemeNone {
		ts := time.Now().UnixMilli()
		signature, err := Sign(c.Scheme, method, path, ts)
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-Signature", signature)
		req.Header.Set("Timestamp", strconv.FormatInt(ts, 10))
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling %s: %w", path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}

	if resp.StatusCode >= 400 {
		if err := tokenRejection(resp.StatusCode, resp.Header, path); err != nil {
			return resp.Header, err
		}
		return resp.Header, &apiError{Status: resp.StatusCode, Path: path, Body: snippet(raw)}
	}

	if out == nil || len(raw) == 0 {
		return resp.Header, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		// The answer itself is not quoted: it can hold a token or a private conversation.
		return resp.Header, fmt.Errorf("decoding %s (%d bytes of %q): %w", path, len(raw), resp.Header.Get("Content-Type"), err)
	}
	return resp.Header, nil
}

func snippet(b []byte) string {
	s := string(bytes.TrimSpace(b))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
