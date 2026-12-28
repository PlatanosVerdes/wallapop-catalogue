package wallapop

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

func TestListingsIn(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"https://es.wallapop.com/item/bici-123":                                      "bici-123",
		"https://wallapop.com/item/bici-123/?utm_source=share#x":                     "bici-123",
		"es.wallapop.com/item/bici-123":                                              "bici-123",
		"HTTPS://ES.WALLAPOP.COM/item/bici-123":                                      "bici-123",
		"¡Mira lo que he encontrado!\nBici, 10 € (https://wallapop.com/item/bici-1)": "bici-1",
		"Mira:https://wallapop.com/item/ma%C3%B1a-1.":                                "maña-1",
		"https://es.wallapop.com/app/chat":                                           "",
		"https://es.wallapop.com/item/":                                              "",
		"https://es.wallapop.com/item/..":                                            "",
		"https://es.wallapop.com/item/a/b":                                           "",
		"https://es.wallapop.com/item/a%2F..%2Fb":                                    "",
		"https://evil.com/item/bici-123":                                             "",
		"https://evil.com/?u=https://es.wallapop.com/item/bici-123":                  "",
		"https://wallapop.com.evil.com/item/bici-123":                                "",
		"https://notwallapop.com/item/bici-123":                                      "",
		"https://wallapop.com@evil.com/item/bici-123":                                "",
		"https://evil.com@wallapop.com/item/bici-123":                                "",
		"https://es.wallapop.com:81/item/bici-123":                                   "",
		"ftp://es.wallapop.com/item/bici-123":                                        "",
		"https://wallapop.com/item/a-1 https://es.wallapop.com/item/a-1/":            "a-1",
		"https://wallapop.com/item/a-1\nhttps://wallapop.com/item/b-2":               "a-1 b-2",
		"sí, a las cinco":                                                            "",
		"":                                                                           "",
	} {
		if got := strings.Join(ListingsIn(text), " "); got != want {
			t.Errorf("%q reads %q", text, got)
		}
	}
}

func TestListing(t *testing.T) {
	t.Parallel()
	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("it left the site for %s", r.URL)
	}))
	defer elsewhere.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if page := strings.HasPrefix(r.URL.Path, "/item/"); page == (r.Header.Get("Authorization") != "") {
			t.Errorf("%s came with the token %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/item/bici-1":
			http.Redirect(w, r, "/item/bici-renamed-1", http.StatusMovedPermanently)
		case "/item/bici-renamed-1":
			io.WriteString(w, `<script>{"props":{"pageProps":{"item":{"id":"abc123","title":{}}}}}</script>`)
		case "/item/away":
			http.Redirect(w, r, elsewhere.URL+"/item/away", http.StatusFound)
		case "/item/odd":
			io.WriteString(w, `<html>`)
		case "/api/v3/items/abc123":
			io.WriteString(w, `{"id":"abc123","title":{"original":" Bici "},"price":{"cash":{"amount":10,"currency":"EUR"}},"user":{"id":"seller"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := newTestClient(srv.URL, &fakeSession{access: "tok"})
	want := Listing{Item{ID: "abc123", Title: "Bici", Slug: "bici-1", Price: Price{10, "EUR"}}, "seller"}
	if got, err := client.Listing(context.Background(), "bici-1"); err != nil || got != want {
		t.Errorf("got %+v, %v", got, err)
	}
	for slug, gone := range map[string]bool{"missing": true, "away": false, "odd": false} {
		if _, err := client.Listing(context.Background(), slug); err == nil || errors.Is(err, ErrNotFound) != gone {
			t.Errorf("%s ended with %v", slug, err)
		}
	}
}

func TestTerms(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]*Terms{
		`{"offer_call_to_action":{"action":"MAKE_OFFER"},"product_price":{"amount":10,"currency":"EUR"}}`:              {Price{10, "EUR"}, true, false},
		`{"offer_call_to_action":{"action":"MAKE_OFFER"},"product_price":{"amount":10.5}}`:                             {Price{10.5, "EUR"}, true, false},
		`{"offer_call_to_action":{"action":"SEE_OFFER"},"product_price":{"amount":10}}`:                                {Price{10, "EUR"}, false, false},
		`{"offer_call_to_action":{"action":"VIEW_OFFER","parameters":{"offer_id":"x"}},"product_price":{"amount":10}}`: {Price{10, "EUR"}, false, true},
		`{"offer_call_to_action":null,"product_price":{"amount":10}}`:                                                  {Price{10, "EUR"}, false, false},
		`{}`: {Price{0, "EUR"}, false, false},
		`{"offer_call_to_action":{"action":"MAKE_OFFER"}}`:                                                nil,
		`{"offer_call_to_action":{"action":"MAKE_OFFER"},"product_price":{"amount":10,"currency":"GBP"}}`: nil,
		`no`: nil,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Method + " " + r.URL.RequestURI(); got != "GET /bff/delivery/items/abc/detail/item-detail" {
				t.Errorf("called %s", got)
			}
			io.WriteString(w, body)
		}))
		got, err := newTestClient(srv.URL, &fakeSession{access: "tok"}).Terms(context.Background(), "abc")
		srv.Close()
		if (want == nil) != (err != nil) || (want != nil && got != *want) {
			t.Errorf("%s reads %+v, %v", body, got, err)
		}
	}
}

func TestLowestOffer(t *testing.T) {
	t.Parallel()
	for price, want := range map[float64]float64{10: 7, 15: 10.5, 9.99: 7, 1: 0.7, 0.01: 0.01, 1160.5: 812.35} {
		if got := LowestOffer(Price{price, "EUR"}); got != (Price{want, "EUR"}) {
			t.Errorf("for %v it is %v, want %v", price, got, want)
		}
	}
}

func TestMakeOffer(t *testing.T) {
	t.Parallel()
	conv := Conversation{SelfID: "me-1", ItemID: "item-1"}
	id := NewOfferID()
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) || id == NewOfferID() {
		t.Errorf("%q is no new uuid v4", id)
	}
	for name, tc := range map[string]struct {
		user   string
		status int // 0 cuts the connection
		is     error
		calls  int
	}{
		"made": {"me-1", 201, nil, 1}, "refused": {"me-1", 409, &apiError{}, 1}, "failing": {"me-1", 502, ErrOutcomeUnknown, 1},
		"cut": {"me-1", 0, ErrOutcomeUnknown, 1}, "of another user": {"me-2", 201, ErrOtherUser, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == PathMe {
					io.WriteString(w, `{"id": "`+tc.user+`"}`)
					return
				}
				calls.Add(1)
				body, _ := io.ReadAll(r.Body)
				want := `POST /api/v3/delivery/buyer/offers {"offer_id":"` + id + `","offer_price_amount":7,"offer_price_currency":"EUR","item_ids":["item-1"]}`
				if got := r.Method + " " + r.URL.Path + " " + string(body); got != want {
					t.Errorf("got  %s\nwant %s", got, want)
				}
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			err := newTestClient(srv.URL, &fakeSession{access: "tok"}).MakeOffer(context.Background(), conv, id, Price{7, "EUR"})
			var refused *apiError
			switch {
			case int(calls.Load()) != tc.calls, (err == nil) != (tc.is == nil):
				t.Errorf("after %d calls: %v", calls.Load(), err)
			case tc.status == 409:
				if !errors.As(err, &refused) || errors.Is(err, ErrOutcomeUnknown) {
					t.Errorf("a refusal came as %v", err)
				}
			case !errors.Is(err, tc.is):
				t.Errorf("it ended with %v", err)
			}
		})
	}
}
