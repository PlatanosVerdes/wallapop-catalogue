package wallapop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Taken from a captured browser request; variables so a change on their side is a redeploy.
var (
	PathItems        = "/api/v3/user/items"
	PathMe           = "/api/v3/users/me"
	PathReactivate   = "/api/v3/items/%s/reactivate"
	ReactivateMethod = "PUT"
	PathItem         = "/api/v3/items/%s"
	PathReserve      = "/api/v3/items/%s/reserve"
	PathActivate     = "/api/v3/items/%s/activate"
	PathActions      = "/api/v3/items/%s/actions-allowed"
	ItemsPageSize    = 100
)

var ErrNoItemsDecoded = errors.New("wallapop: the items response carried no recognisable list")

// HeaderNextPage carries the cursor; the body's meta object comes back empty.
const HeaderNextPage = "X-NextPage"

type Price struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

// Flag is the API's yes/no: {"flag": true}, or absent for no.
type Flag struct {
	Flag bool `json:"flag"`
}

type Item struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	CategoryID   string `json:"category_id"`
	Slug         string `json:"slug"`
	CreatedDate  int64  `json:"created_date"`
	ModifiedDate int64  `json:"modified_date"`
	Price        Price  `json:"price"`
	Expired      *Flag  `json:"expired"`
	Reserved     *Flag  `json:"reserved"`
	LimitStatus  string `json:"limit_status"`
}

// Inactive is a listing nobody sees because the account has more than it may.
func (i Item) Inactive() bool {
	return i.LimitStatus == "listing_limit_exceeded" || i.LimitStatus == "listing_quota_exceeded"
}

func (i Item) Modified() time.Time { return timeFromMillis(i.ModifiedDate) }

func timeFromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

func (i Item) NeedsReactivation() bool { return i.Expired != nil && i.Expired.Flag }

func (i Item) IsReserved() bool { return i.Reserved != nil && i.Reserved.Flag }

func (i Item) String() string {
	return fmt.Sprintf("%s (%.0f %s)", i.Title, i.Price.Amount, i.Price.Currency)
}

type profile struct {
	ID        string `json:"id"`
	MicroName string `json:"micro_name"`
}

func (c *Client) me(ctx context.Context) (profile, error) {
	var me profile
	_, err := c.do(ctx, http.MethodGet, PathMe, nil, nil, &me)
	return me, err
}

// Nickname is the name the profile shows, like "J G.".
func (c *Client) Nickname(ctx context.Context) (string, error) {
	me, err := c.me(ctx)
	return me.MicroName, err
}

func (c *Client) MyItems(ctx context.Context) ([]Item, error) {
	var all []Item
	next := ""
	for page := 0; page < 50; page++ {
		query := url.Values{}
		query.Set("limit", strconv.Itoa(ItemsPageSize))
		if next != "" {
			query.Set("next_page", next)
		}

		var raw json.RawMessage
		header, err := c.do(ctx, "GET", PathItems, query, nil, &raw)
		if err != nil {
			return nil, err
		}
		items, err := decodeItems(raw)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)

		next = header.Get(HeaderNextPage)
		if next == "" || len(items) == 0 {
			break
		}
	}
	return all, nil
}

func decodeItems(raw json.RawMessage) ([]Item, error) {
	var wrapped struct {
		Data []Item `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Data != nil {
		return wrapped.Data, nil
	}
	var bare []Item
	if err := json.Unmarshal(raw, &bare); err == nil {
		return bare, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrNoItemsDecoded, snippet(raw))
}

// Reactivate succeeds with a 204 and no body.
func (c *Client) Reactivate(ctx context.Context, itemID string) error {
	_, err := c.do(ctx, ReactivateMethod, fmt.Sprintf(PathReactivate, itemID), nil, nil, nil)
	return err
}

func (c *Client) Reserve(ctx context.Context, itemID string, reserved bool) error {
	path, err := pathWithID(PathReserve, itemID)
	if err != nil {
		return err
	}
	body := struct {
		Reserved bool `json:"reserved"`
	}{reserved}
	_, err = c.do(ctx, http.MethodPut, path, nil, body, nil)
	return err
}

// DeleteItem answers ErrNotFound for a listing that was already gone.
func (c *Client) DeleteItem(ctx context.Context, itemID string) error {
	path, err := pathWithID(PathItem, itemID)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodDelete, path, nil, nil, nil)
	return err
}

// ActivateItem asks to show an inactive listing again. The account's limit still decides.
func (c *Client) ActivateItem(ctx context.Context, itemID string) error {
	path, err := pathWithID(PathActivate, itemID)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPut, path, nil, struct{}{}, nil)
	return err
}

const (
	ActionReserve = "reserve"
	ActionDelete  = "delete"
	actionShare   = "share"
)

// Actions is whether each thing can be done to a listing now. Nil means it is not known.
type Actions map[string]bool

func (a Actions) Refused(action string) bool {
	allowed, known := a[action]
	return known && !allowed
}

// Locked means nothing can be changed, as while a request for the listing is under way.
func (a Actions) Locked() bool {
	for action, allowed := range a {
		if allowed && action != actionShare {
			return false
		}
	}
	return len(a) > 0
}

func (c *Client) ItemActions(ctx context.Context, itemID string) (Actions, error) {
	path, err := pathWithID(PathActions, itemID)
	if err != nil {
		return nil, err
	}
	var list []struct {
		Type    string `json:"type"`
		Allowed bool   `json:"allowed"`
	}
	if _, err := c.do(ctx, http.MethodGet, path, nil, nil, &list); err != nil {
		return nil, err
	}
	actions := Actions{}
	for _, action := range list {
		actions[action.Type] = action.Allowed
	}
	return actions, nil
}

// pathWithID refuses an empty id, which would address the whole collection.
func pathWithID(format, id string) (string, error) {
	if id == "" {
		return "", fmt.Errorf("wallapop: no id for %s", format)
	}
	return fmt.Sprintf(format, url.PathEscape(id)), nil
}
