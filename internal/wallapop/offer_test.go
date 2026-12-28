package wallapop

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOffer(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "offer.json"))
	if err != nil {
		t.Fatal(err)
	}
	open := Offer{ID: "offer-1", Price: Price{90, "EUR"}, Asking: Price{1160.5, "EUR"}, Items: 1,
		Status: "Pendiente de respuesta", Accept: true, Decline: true, Counter: true}
	with := func(change func(*Offer)) *Offer {
		o := open
		change(&o)
		return &o
	}
	for name, tc := range map[string]struct {
		status   int
		old, new string // replaced in the answer
		want     *Offer
		err      error
	}{
		"to answer":           {want: &open},
		"without accepting":   {old: `"accept_offer"`, new: `"something_else"`, want: with(func(o *Offer) { o.Accept = false })},
		"without its asking":  {old: `"1.160,50 €"`, new: `null`, want: with(func(o *Offer) { o.Asking = Price{} })},
		"an odd price":        {old: `"90,00 €"`, new: `"free"`},
		"another currency":    {old: `"90,00 €"`, new: `"90,00 $"`},
		"no status":           {old: `"Pendiente de respuesta"`, new: `""`},
		"actions of another":  {old: `"offer_id": "offer-1"`, new: `"offer_id": "offer-2"`},
		"actions of no shape": {old: `"actions": [`, new: `"actions": "none", "x": [`},
		"gone":                {status: 404, err: ErrNotFound},
		"failing":             {status: 500},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := string(raw)
			if tc.old != "" {
				if !strings.Contains(body, tc.old) {
					t.Fatalf("the fixture has no %s", tc.old)
				}
				body = strings.ReplaceAll(body, tc.old, tc.new)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Method + " " + r.URL.RequestURI(); got != "GET /bff/delivery/offer-details?offer_id=offer-1" {
					t.Errorf("called %s", got)
				}
				w.WriteHeader(max(tc.status, http.StatusOK))
				io.WriteString(w, body)
			}))
			defer srv.Close()
			got, err := newTestClient(srv.URL, &fakeSession{access: "tok"}).Offer(context.Background(), "offer-1")
			if tc.want == nil {
				if err == nil || (tc.err != nil && !errors.Is(err, tc.err)) {
					t.Errorf("got %+v, %v", got, err)
				}
				return
			}
			if err != nil || got != *tc.want {
				t.Errorf("got  %+v, %v\nwant %+v", got, err, *tc.want)
			}
		})
	}
}

func TestOfferStates(t *testing.T) {
	t.Parallel()
	for status, want := range map[string][4]bool{ // accepted, rejected, bought, closed
		"Pendiente de respuesta": {},
		"Oferta aceptada":        {true, false, false, false},
		"Oferta rechazada":       {false, true, false, true},
		"Oferta caducada":        {false, false, false, true},
		"Oferta canjeada":        {false, false, true, true},
		"Something new":          {},
	} {
		o := Offer{Status: status}
		if got := [4]bool{o.Accepted(), o.Rejected(), o.Bought(), o.Closed()}; got != want {
			t.Errorf("%q reads as %v, want %v", status, got, want)
		}
	}
}

func TestParsePrice(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]float64{
		"95": 95, "95,50": 95.5, "95.5": 95.5, "95 €": 95, " 95€ ": 95, "95 euros": 95, "100,00\u00a0€": 100,
		"1.200,50 €": 1200.5, "1.200": 1200, "0": 0,
	} {
		if got, err := ParsePrice(text); err != nil || got != (Price{want, "EUR"}) {
			t.Errorf("%q reads %v, %v", text, got, err)
		}
	}
	for _, text := range []string{"", "€", "abc", "-5", "95 o 100", "95,505", "9 5", "1,200.50", "95 $", "1e3"} {
		if got, err := ParsePrice(text); err == nil {
			t.Errorf("%q reads %v", text, got)
		}
	}
}

func TestAnAnswerToAnOfferInDoubt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status int // 0 cuts the connection
		doubt  bool
	}{
		"refused": {409, false}, "not allowed": {403, false}, "gone": {404, false},
		"failing": {500, true}, "a gateway": {504, true}, "a timeout": {408, true}, "cut": {0, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(tc.status)
			}))
			client := newTestClient(srv.URL, &fakeSession{access: "tok"})
			err := client.AcceptOffer(context.Background(), "o")
			srv.Close()
			if err == nil || errors.Is(err, ErrOutcomeUnknown) != tc.doubt || calls != 1 {
				t.Errorf("after %d calls: %v", calls, err)
			}
			if err := client.AcceptOffer(context.Background(), "o"); err == nil || errors.Is(err, ErrOutcomeUnknown) {
				t.Errorf("with nobody there: %v", err)
			}
		})
	}
}

// The calls that change something, against a server that records them.
func TestWrites(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		call func(*Client) error
		want string
	}{
		"reserve":   {func(c *Client) error { return c.Reserve(context.Background(), "a/b", true) }, `PUT /api/v3/items/a%2Fb/reserve {"reserved":true}`},
		"unreserve": {func(c *Client) error { return c.Reserve(context.Background(), "a", false) }, `PUT /api/v3/items/a/reserve {"reserved":false}`},
		"delete":    {func(c *Client) error { return c.DeleteItem(context.Background(), "a") }, `DELETE /api/v3/items/a `},
		"accept":    {func(c *Client) error { return c.AcceptOffer(context.Background(), "o") }, `PATCH /api/v3/delivery/offers/o/status {"status":"ACCEPTED"}`},
		"decline":   {func(c *Client) error { return c.DeclineOffer(context.Background(), "o") }, `PATCH /api/v3/delivery/offers/o/status {"status":"DECLINED"}`},
		"counter": {func(c *Client) error { return c.CounterOffer(context.Background(), "o", Price{95.5, "EUR"}) },
			`PATCH /api/v3/delivery/offers/o/offer-price {"offer_price_amount":95.5,"offer_price_currency":"EUR"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got []string
			status := http.StatusNoContent
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				got = append(got, r.Method+" "+r.URL.EscapedPath()+" "+string(body))
				w.WriteHeader(status)
			}))
			defer srv.Close()
			client := newTestClient(srv.URL, &fakeSession{access: "tok"})

			if err := tc.call(client); err != nil {
				t.Fatal(err)
			}
			status = http.StatusNotFound
			if err := tc.call(client); !errors.Is(err, ErrNotFound) {
				t.Errorf("a 404 came as %v", err)
			}
			status = http.StatusBadGateway
			if err := tc.call(client); err == nil || errors.Is(err, ErrNotFound) {
				t.Errorf("a 502 came as %v", err)
			}
			if len(got) != 3 {
				t.Fatalf("%d calls: %q", len(got), got)
			}
			for _, call := range got {
				if call != tc.want {
					t.Errorf("got  %s\nwant %s", call, tc.want)
				}
			}
		})
	}
}

func TestEmptyIDsAreRefusedBeforeCalling(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("called %s %s", r.Method, r.URL)
	}))
	defer srv.Close()
	client := newTestClient(srv.URL, &fakeSession{access: "tok"})
	ctx := context.Background()

	for _, ids := range [][2]string{{"", "item"}, {"buyer", ""}} {
		if _, err := client.Purchases(ctx, ids[0], ids[1]); err == nil {
			t.Errorf("purchases asked for %q", ids)
		}
	}
	if _, err := client.Offer(ctx, ""); err == nil {
		t.Error("an offer was asked without id")
	}
	if client.DeleteItem(ctx, "") == nil || client.Reserve(ctx, "", true) == nil || client.AcceptOffer(ctx, "") == nil ||
		client.DeclineOffer(ctx, "") == nil || client.CounterOffer(ctx, "", Price{1, "EUR"}) == nil {
		t.Error("an empty id was accepted")
	}
}
