package wallapop

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
)

// The refresh token is encrypted in the NextAuth cookie, so a fresh access token comes from
// asking the web server for the session, as getSession() does.
const (
	DefaultWebURL = "https://es.wallapop.com"
	PathSession   = "/api/auth/session"
)

const (
	// headerUnauthorized says which token expired: retry, or wake a human.
	headerUnauthorized = "x-wallapop-unauthorized"

	reasonAccessExpired  = "ACCESS_TOKEN_EXPIRED"
	reasonRefreshExpired = "REFRESH_TOKEN_EXPIRED"
)

type TokenSource interface {
	AccessToken() string
	Renew(ctx context.Context, used string, mint func(ctx context.Context, cookieName, cookieValue string) (session.Renewal, error)) error
}

// RenewSession is safe to call from several clients that share one session.
func (c *Client) RenewSession(ctx context.Context) error {
	return c.renew(ctx, c.Session.AccessToken())
}

func (c *Client) renew(ctx context.Context, used string) error {
	if err := c.Session.Renew(ctx, used, c.mint); err != nil {
		return fmt.Errorf("renewing the session: %w", err)
	}
	return nil
}

// mint hands the cookie back too: it rotates on every read. No error may quote the answer, which
// holds tokens.
func (c *Client) mint(ctx context.Context, name, value string) (session.Renewal, error) {
	var none session.Renewal
	if value == "" {
		return none, fmt.Errorf("%w: no session cookie stored", ErrUnauthorized)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.WebURL+PathSession, nil)
	if err != nil {
		return none, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", "es,en-US;q=0.9")
	req.Header.Set("User-Agent", c.UserAgent)
	req.Header.Set("Referer", c.WebURL+"/")
	req.Header.Set("Cookie", name+"="+value)

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return none, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return none, err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return none, fmt.Errorf("%w: %s answered 401", ErrUnauthorized, PathSession)
	case resp.StatusCode >= 400:
		return none, &apiError{Status: resp.StatusCode, Path: PathSession, Body: snippet(raw)}
	}

	var answer struct {
		Token   string `json:"token"`
		Expires string `json:"expires"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return none, fmt.Errorf("decoding the session answer: %w", err)
	}
	// An expired or revoked cookie is answered with an empty session, not an error.
	if answer.Token == "" {
		return none, fmt.Errorf("%w: the session endpoint returned no token", ErrUnauthorized)
	}

	expires, err := time.Parse(time.RFC3339, answer.Expires)
	if err != nil {
		expires = time.Time{}
	}
	return session.Renewal{Access: answer.Token, Cookie: rolledCookie(resp.Cookies(), name), Expires: expires}, nil
}

func rolledCookie(cookies []*http.Cookie, name string) string {
	for _, cookie := range cookies {
		if cookie.Name == name && cookie.Value != "" {
			return cookie.Value
		}
	}
	return ""
}

// tokenRejection is nil when the answer says nothing about the session. As in the web app, a bare 403
// is about that one call.
func tokenRejection(status int, header http.Header, path string) error {
	reason := header.Get(headerUnauthorized)
	switch {
	case reason == reasonRefreshExpired:
		return fmt.Errorf("%w: the session can no longer be renewed", ErrUnauthorized)
	case reason == reasonAccessExpired, status == http.StatusUnauthorized:
		return fmt.Errorf("%w (%d on %s)", ErrAccessExpired, status, path)
	}
	return nil
}
