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
	PathOffers = "/api/v3/delivery/seller/requests"
	PathOffer  = "/api/v3/delivery/seller/requests/%s"

	OfferPending = "pending"
)

// Offer can be rejected from here but not accepted: that takes a drop-off mode and a carrier picked on
// a screen of theirs.
type Offer struct {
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

// Offers is how to go from a conversation to its offers: the id in a chat's offer link is not known to
// be theirs.
func (c *Client) Offers(ctx context.Context, buyerID, itemID string) ([]Offer, error) {
	if buyerID == "" || itemID == "" {
		return nil, errors.New("wallapop: offers need a buyer and a listing")
	}
	query := url.Values{}
	query.Set("buyer_user_hash", buyerID)
	query.Set("item_hash", itemID)

	var requests []sellerRequest
	if _, err := c.do(ctx, http.MethodGet, PathOffers, query, nil, &requests); err != nil {
		return nil, err
	}
	var offers []Offer
	for _, r := range requests {
		offer, err := r.offer()
		if err != nil {
			return nil, err
		}
		offer.BuyerID = cmp.Or(offer.BuyerID, buyerID)
		offer.ItemID = cmp.Or(offer.ItemID, itemID)
		offers = append(offers, offer)
	}
	return offers, nil
}

// Offer reads again one that Offers answered.
func (c *Client) Offer(ctx context.Context, id string) (Offer, error) {
	path, err := pathWithID(PathOffer, id)
	if err != nil {
		return Offer{}, err
	}
	var request sellerRequest
	if _, err := c.do(ctx, http.MethodGet, path, nil, nil, &request); err != nil {
		return Offer{}, err
	}
	return request.offer()
}

func (r sellerRequest) offer() (Offer, error) {
	if r.ID == "" || r.Status.Request == "" {
		return Offer{}, errors.New("wallapop: an offer came without id or status")
	}
	offer := Offer{
		ID:        string(r.ID),
		Status:    r.Status.Request,
		Amount:    r.OfferedPrice,
		BuyerID:   string(r.BuyerUserHash),
		ExpiresAt: looseTime(r.ExpiresAt),
		ItemID:    string(r.ItemHash),
		Items:     len(r.Items),
		Bundle:    r.BundleID != "",
	}
	if offer.ItemID == "" && len(r.Items) > 0 {
		offer.ItemID = string(r.Items[0].ItemHash)
	}
	return offer, nil
}

func (c *Client) RejectOffer(ctx context.Context, id string) error {
	path, err := pathWithID(PathOffer, id)
	if err != nil {
		return err
	}
	body := struct {
		Status string `json:"status"`
	}{"rejected"}
	_, err = c.do(ctx, http.MethodPatch, path, nil, body, nil)
	return err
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
