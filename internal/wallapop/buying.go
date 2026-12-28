package wallapop

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const (
	PathTerms     = "/bff/delivery/items/%s/detail/item-detail"
	PathMakeOffer = "/api/v3/delivery/buyer/offers"

	pathListingPage = "/item/"

	// lowestOffer is the percentage of the price below which the site takes no offer.
	lowestOffer = 70
)

// IsSite says whether a link goes to Wallapop.
func IsSite(u *url.URL) bool {
	host := strings.ToLower(u.Host)
	return host == "wallapop.com" || strings.HasSuffix(host, ".wallapop.com")
}

var (
	webLink     = regexp.MustCompile(`(?i)https?://`)
	listingSlug = regexp.MustCompile(`^[\p{L}\p{N}_-]+$`)
)

// ListingsIn finds the links to listings in a text, like the one the app shares, and answers their slugs.
func ListingsIn(text string) []string {
	var slugs []string
	for _, word := range strings.Fields(text) {
		if at := webLink.FindStringIndex(word); at != nil {
			word = word[at[0]:]
		} else {
			word = "https://" + word
		}
		u, err := url.Parse(strings.TrimRight(word, `.,;:!?)]>"'»`))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || !IsSite(u) {
			continue
		}
		slug, ok := strings.CutPrefix(strings.TrimSuffix(u.Path, "/"), pathListingPage)
		if ok && listingSlug.MatchString(slug) && !slices.Contains(slugs, slug) {
			slugs = append(slugs, slug)
		}
	}
	return slugs
}

// pageItemID is the only place with the id of a listing known by its link.
var pageItemID = regexp.MustCompile(`"item":\{"id":"([a-z0-9]+)"`)

// Listing is anybody's. Its item has only the id, title, slug and price.
type Listing struct {
	Item
	// SellerID may be empty.
	SellerID string
}

func (c *Client) Listing(ctx context.Context, slug string) (Listing, error) {
	id, err := c.listingID(ctx, slug)
	if err != nil {
		return Listing{}, err
	}
	path, err := pathWithID(PathItem, id)
	if err != nil {
		return Listing{}, err
	}
	var answer struct {
		Title struct {
			Original string `json:"original"`
		} `json:"title"`
		Price struct {
			Cash Price `json:"cash"`
		} `json:"price"`
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if _, err := c.do(ctx, http.MethodGet, path, nil, nil, &answer); err != nil {
		return Listing{}, err
	}
	item := Item{ID: id, Title: strings.TrimSpace(answer.Title.Original), Slug: slug, Price: answer.Price.Cash}
	return Listing{Item: item, SellerID: answer.User.ID}, nil
}

func (c *Client) listingID(ctx context.Context, slug string) (string, error) {
	page := pathListingPage + url.PathEscape(slug)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.WebURL+page, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Accept-Language", "es,en-US;q=0.9")
	req.Header.Set("User-Agent", c.UserAgent)

	resp, err := c.staying(req.URL).Do(req)
	if err != nil {
		return "", fmt.Errorf("opening the listing: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", &apiError{Status: resp.StatusCode, Path: page}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return "", fmt.Errorf("reading the listing: %w", err)
	}
	found := pageItemID.FindSubmatch(raw)
	if found == nil {
		return "", errors.New("wallapop: the page of the listing has no id")
	}
	return string(found[1]), nil
}

// staying is the client without the redirects that leave the site.
func (c *Client) staying(from *url.URL) *http.Client {
	client := *c.HTTP
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		inside := req.URL.Scheme == from.Scheme && (req.URL.Host == from.Host || IsSite(req.URL))
		if !inside || len(via) >= 5 {
			return errors.New("wallapop: it redirects somewhere else")
		}
		return nil
	}
	return &client
}

// Terms is whether the user of the session can make an offer for a listing now, and its price.
type Terms struct {
	Price    Price
	CanOffer bool
	// HasOffer means that one of theirs is still open, and the site takes one at a time.
	HasOffer bool
}

// LowestOffer is the least that can be offered for something at this price.
func LowestOffer(price Price) Price {
	cents := (price.Cents()*lowestOffer + 99) / 100
	return Price{Amount: float64(cents) / 100, Currency: price.Currency}
}

func (c *Client) Terms(ctx context.Context, itemID string) (Terms, error) {
	path, err := pathWithID(PathTerms, itemID)
	if err != nil {
		return Terms{}, err
	}
	var detail struct {
		Offer struct {
			Action string `json:"action"`
		} `json:"offer_call_to_action"`
		Price Price `json:"product_price"`
	}
	if _, err := c.do(ctx, http.MethodGet, path, nil, nil, &detail); err != nil {
		return Terms{}, err
	}
	terms := Terms{Price: detail.Price, CanOffer: detail.Offer.Action == "MAKE_OFFER", HasOffer: detail.Offer.Action == "VIEW_OFFER"}
	terms.Price.Currency = cmp.Or(terms.Price.Currency, "EUR")
	if terms.CanOffer && (terms.Price.Cents() <= 0 || terms.Price.Currency != "EUR") {
		return Terms{}, errors.New("wallapop: a listing that takes offers came without a price in euros")
	}
	return terms, nil
}

// UserID is who the session belongs to.
func (c *Client) UserID(ctx context.Context) (string, error) {
	me, err := c.me(ctx)
	if err == nil && me.ID == "" {
		err = fmt.Errorf("wallapop: %s answered no user id", PathMe)
	}
	return me.ID, err
}

// NewOfferID makes the id of an offer, which is ours to choose: it has to be saved before MakeOffer.
func NewOfferID() string { return randomUUID() }

// MakeOffer offers a price for the listing of a conversation, which may not have started yet. It costs
// nothing. As with the answers to an offer, ErrOutcomeUnknown means that it may have been made.
func (c *Client) MakeOffer(ctx context.Context, conv Conversation, offerID string, price Price) error {
	if offerID == "" || conv.ItemID == "" {
		return errors.New("wallapop: an offer needs an id and a listing")
	}
	return c.writeOffer(ctx, conv, http.MethodPost, PathMakeOffer, struct {
		ID       string   `json:"offer_id"`
		Amount   float64  `json:"offer_price_amount"`
		Currency string   `json:"offer_price_currency"`
		Items    []string `json:"item_ids"`
	}{offerID, price.Amount, price.Currency, []string{conv.ItemID}})
}
