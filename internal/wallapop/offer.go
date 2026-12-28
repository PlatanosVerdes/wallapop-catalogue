package wallapop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

const (
	PathOffers      = "/api/v3/delivery/seller/requests"
	PathOffer       = "/api/v3/delivery/seller/requests/%s"
	PathAcceptOffer = "/api/v3/delivery/seller/requests/%s/accept"

	OfferPending = "pending"

	handoverLocal = "LOCAL"
)

// ErrNotAcceptable means the offer can only be accepted in Wallapop itself.
var ErrNotAcceptable = errors.New("wallapop: the offer cannot be accepted from here")

type Offer struct {
	ID         string
	Status     string // "pending", "accepted"...
	Amount     Price
	BuyerID    string
	ItemID     string
	ExpiresAt  time.Time
	Acceptable bool // false when accepting needs a choice only the app offers
	Why        string

	// DropOffMode and Carrier are how the seller chose to ship. The API does not suggest them.
	DropOffMode string
	Carrier     string
}

type sellerRequest struct {
	ID            string `json:"id"`
	BuyerUserHash string `json:"buyer_user_hash"`
	OfferedPrice  Price  `json:"offered_price"`
	HandoverMode  string `json:"handover_mode"`
	Status        struct {
		Request string `json:"request"`
	} `json:"status"`
	ExpiresAt json.RawMessage `json:"expires_at"`
	Items     []struct {
		ItemHash string `json:"item_hash"`
	} `json:"items"`
}

func (c *Client) Offers(ctx context.Context, buyerID, itemID string) ([]Offer, error) {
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
		if offer.ItemID == "" {
			offer.ItemID = itemID
		}
		offers = append(offers, offer)
	}
	return offers, nil
}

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
		ID:        r.ID,
		Status:    r.Status.Request,
		Amount:    r.OfferedPrice,
		BuyerID:   r.BuyerUserHash,
		ExpiresAt: looseTime(r.ExpiresAt),
	}
	if len(r.Items) > 0 {
		offer.ItemID = r.Items[0].ItemHash
	}
	// Never Acceptable: accepting takes a drop-off mode and a carrier picked on a screen of theirs.
	switch {
	case r.Status.Request != OfferPending:
		offer.Why = "La oferta ya no está pendiente."
	case r.HandoverMode == handoverLocal:
		offer.Why = "Es una venta en persona: hay que aceptarla en Wallapop."
	default:
		offer.Why = "Hay que elegir cómo enviar el paquete: acéptala en Wallapop."
	}
	return offer, nil
}

// AcceptOffer can be retried: Wallapop gets the same transaction id for the same offer every time.
func (c *Client) AcceptOffer(ctx context.Context, offer Offer) error {
	if !offer.Acceptable || offer.DropOffMode == "" || offer.Carrier == "" {
		return fmt.Errorf("%w: %s", ErrNotAcceptable, offer.Why)
	}
	path, err := pathWithID(PathAcceptOffer, offer.ID)
	if err != nil {
		return err
	}
	body := struct {
		DropOffMode   string `json:"drop_off_mode"`
		Carrier       string `json:"carrier"`
		TransactionID string `json:"transaction_id"`
	}{offer.DropOffMode, offer.Carrier, uuidFrom("accept " + offer.ID)}
	_, err = c.do(ctx, http.MethodPost, path, nil, body, nil)
	return err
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
