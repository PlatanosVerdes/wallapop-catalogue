package wallapop

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

const (
	PathOffer       = "/bff/delivery/offer-details"
	PathOfferStatus = "/api/v3/delivery/offers/%s/status"
	PathOfferPrice  = "/api/v3/delivery/offers/%s/offer-price"
)

// Offer is a price somebody proposes: nobody has paid yet. Its id is the one in the chat's link.
type Offer struct {
	ID    string
	Price Price
	// Asking is what the seller asks for it all, zero when the site does not say.
	Asking Price
	Items  int
	// Listings are the ids of what it is about, or their titles where the site gives none.
	Listings string
	// Status is the site's own text, in Spanish.
	Status string
	// What the user of the session can do now.
	Accept, Decline, Counter bool
}

// Answerable means it is the user's turn.
func (o Offer) Answerable() bool { return o.Accept || o.Decline }

// Awaiting means it is the other person's turn.
func (o Offer) Awaiting() bool { return !o.Answerable() && o.says("pendiente de respuesta") }

func (o Offer) Expired() bool { return o.says("caducad") }

func (o Offer) Rejected() bool { return o.says("rechazad") }

// Closed means nothing else can happen to it.
func (o Offer) Closed() bool { return o.Rejected() || o.Expired() || o.Bought() }

func (o Offer) Bought() bool { return o.says("canjead") }

func (o Offer) Accepted() bool { return SaysAccepted(o.Status) }

// SaysAccepted reads a status, or what the chat says about an offer.
func SaysAccepted(text string) bool {
	return strings.Contains(strings.ToLower(text), "oferta aceptada")
}

func (o Offer) says(word string) bool { return strings.Contains(strings.ToLower(o.Status), word) }

type offerDetails struct {
	Info struct {
		Price struct {
			Value string `json:"value"`
		} `json:"price"`
		ItemsPrice struct {
			Value string `json:"value"`
		} `json:"items_price"`
		Items []json.RawMessage `json:"items"`
	} `json:"offer_info"`
	Status struct {
		Status  string        `json:"status"`
		Actions []offerAction `json:"actions"`
	} `json:"offer_status"`
}

type offerAction struct {
	State  string `json:"state"`
	Action struct {
		Type    string `json:"action_type"`
		Payload struct {
			Name        string          `json:"name"`
			Destination string          `json:"destination"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"payload"`
	} `json:"action"`
}

func (c *Client) Offer(ctx context.Context, offerID string) (Offer, error) {
	if offerID == "" {
		return Offer{}, errors.New("wallapop: no id for an offer")
	}
	var details offerDetails
	if _, err := c.do(ctx, http.MethodGet, PathOffer, url.Values{"offer_id": {offerID}}, nil, &details); err != nil {
		return Offer{}, err
	}
	return details.offer(offerID)
}

func (d offerDetails) offer(offerID string) (Offer, error) {
	price, err := ParsePrice(d.Info.Price.Value)
	if err != nil {
		return Offer{}, fmt.Errorf("reading an offer: %w", err)
	}
	if d.Status.Status == "" {
		return Offer{}, errors.New("wallapop: an offer came without status")
	}
	offer := Offer{ID: offerID, Price: price, Items: len(d.Info.Items), Status: d.Status.Status}
	if asking, err := ParsePrice(d.Info.ItemsPrice.Value); err == nil {
		offer.Asking = asking
	}
	var listings []string
	for _, item := range d.Info.Items {
		// The title stands in for an id where the site gives none.
		listings = append(listings, cmp.Or(idIn(item, "item_hash_id"), idIn(item, "item_id"), idIn(item, "id"), idIn(item, "title")))
	}
	for _, a := range d.Status.Actions {
		payload := a.Action.Payload
		if about := idIn(payload.Parameters, "offer_id"); about != "" && about != offerID {
			return Offer{}, errors.New("wallapop: an offer came with the actions of another")
		}
		listings = append(listings, idIn(payload.Parameters, "item_hash_id"), idIn(payload.Parameters, "bundle_id"))
		if strings.EqualFold(a.State, "disabled") {
			continue
		}
		switch a.Action.Type + " " + payload.Name + payload.Destination {
		case "user_action accept_offer":
			offer.Accept = true
		case "user_action decline_offer":
			offer.Decline = true
		case "native_navigation counter_offer":
			offer.Counter = true
		}
	}
	slices.Sort(listings)
	offer.Listings = strings.TrimSpace(strings.Join(slices.Compact(listings), " "))
	return offer, nil
}

// AcceptOffer lets the buyer buy at that price for 24 hours. The listing is not reserved.
func (c *Client) AcceptOffer(ctx context.Context, conv Conversation, offerID string) error {
	return c.setOfferStatus(ctx, conv, offerID, "ACCEPTED")
}

func (c *Client) DeclineOffer(ctx context.Context, conv Conversation, offerID string) error {
	return c.setOfferStatus(ctx, conv, offerID, "DECLINED")
}

func (c *Client) setOfferStatus(ctx context.Context, conv Conversation, offerID, status string) error {
	return c.changeOffer(ctx, conv, PathOfferStatus, offerID, struct {
		Status string `json:"status"`
	}{status})
}

func (c *Client) CounterOffer(ctx context.Context, conv Conversation, offerID string, price Price) error {
	return c.changeOffer(ctx, conv, PathOfferPrice, offerID, struct {
		Amount   float64 `json:"offer_price_amount"`
		Currency string  `json:"offer_price_currency"`
	}{price.Amount, price.Currency})
}

func (c *Client) changeOffer(ctx context.Context, conv Conversation, format, offerID string, body any) error {
	path, err := pathWithID(format, offerID)
	if err != nil {
		return err
	}
	return c.writeOffer(ctx, conv, http.MethodPatch, path, body)
}

// writeOffer answers ErrOutcomeUnknown unless the site took it or clearly refused it.
func (c *Client) writeOffer(ctx context.Context, conv Conversation, method, path string, body any) error {
	if err := c.checkUser(ctx, conv); err != nil {
		return err
	}
	_, err := c.do(ctx, method, path, nil, body, nil)
	var answer *apiError
	switch {
	case err == nil, errors.Is(err, ErrUnauthorized), neverLeft(err):
		return err
	case errors.As(err, &answer) && answer.Status < 500 && answer.Status != http.StatusRequestTimeout:
		return err
	}
	return fmt.Errorf("%w: %w", ErrOutcomeUnknown, err)
}
