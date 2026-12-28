package wallapop

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"
)

const (
	PathPurchases = "/api/v3/delivery/seller/requests"

	PurchasePending = "pending"
)

// Purchase is already paid, unlike an Offer, and their ids have nothing to do with each other.
type Purchase struct {
	ID      string
	Status  string // "pending", "accepted"...
	Amount  Price
	BuyerID string
	ItemID  string
	// Items is how many listings came with it, which a bundle may leave out.
	Items     int
	Bundle    bool
	ExpiresAt time.Time
}

type sellerRequest struct {
	ID            id    `json:"id"`
	BuyerUserHash id    `json:"buyer_user_hash"`
	OfferedPrice  Price `json:"offered_price"`
	Status        struct {
		Request string `json:"request"`
	} `json:"status"`
	ExpiresAt json.RawMessage `json:"expires_at"`
	BundleID  id              `json:"bundle_id"`
	ItemHash  id              `json:"item_hash"`
	Items     []struct {
		ItemHash id `json:"item_hash"`
	} `json:"items"`
}

func (c *Client) Purchases(ctx context.Context, buyerID, itemID string) ([]Purchase, error) {
	if buyerID == "" || itemID == "" {
		return nil, errors.New("wallapop: purchases need a buyer and a listing")
	}
	query := url.Values{}
	query.Set("buyer_user_hash", buyerID)
	query.Set("item_hash", itemID)

	var requests []sellerRequest
	if _, err := c.do(ctx, http.MethodGet, PathPurchases, query, nil, &requests); err != nil {
		return nil, err
	}
	var purchases []Purchase
	for _, r := range requests {
		purchase, err := r.purchase()
		if err != nil {
			return nil, err
		}
		purchase.BuyerID = cmp.Or(purchase.BuyerID, buyerID)
		purchase.ItemID = cmp.Or(purchase.ItemID, itemID)
		purchases = append(purchases, purchase)
	}
	return purchases, nil
}

func (r sellerRequest) purchase() (Purchase, error) {
	if r.ID == "" || r.Status.Request == "" {
		return Purchase{}, errors.New("wallapop: a purchase came without id or status")
	}
	purchase := Purchase{
		ID:        string(r.ID),
		Status:    r.Status.Request,
		Amount:    r.OfferedPrice,
		BuyerID:   string(r.BuyerUserHash),
		ExpiresAt: looseTime(r.ExpiresAt),
		ItemID:    string(r.ItemHash),
		Items:     len(r.Items),
		Bundle:    r.BundleID != "",
	}
	if purchase.ItemID == "" && len(r.Items) > 0 {
		purchase.ItemID = string(r.Items[0].ItemHash)
	}
	return purchase, nil
}

// looseTime takes what the web app does, a date or milliseconds; anything else is no date.
func looseTime(raw json.RawMessage) time.Time {
	var ms int64
	if json.Unmarshal(raw, &ms) == nil {
		return timeFromMillis(ms)
	}
	var at time.Time
	if json.Unmarshal(raw, &at) == nil {
		return at
	}
	return time.Time{}
}
