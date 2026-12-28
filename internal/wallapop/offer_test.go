package wallapop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestOffers(t *testing.T) {
	t.Parallel()
	client := serveFixture(t, "offers.json", func(r *http.Request) {
		if got := r.URL.RequestURI(); got != "/api/v3/delivery/seller/requests?buyer_user_hash=buyer-1&item_hash=item-9" {
			t.Errorf("called %s", got)
		}
	})
	got, err := client.Offers(context.Background(), "buyer-1", "item-9")
	if err != nil {
		t.Fatal(err)
	}

	want := []Offer{
		{ID: "offer-1", Status: "pending", Amount: Price{140.5, "EUR"}, BuyerID: "buyer-1", ItemID: "item-1",
			ExpiresAt: time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC), Why: "Hay que elegir cómo enviar el paquete: acéptala en Wallapop."},
		{ID: "offer-2", Status: "pending", Amount: Price{130, "EUR"}, BuyerID: "buyer-1", ItemID: "item-9",
			ExpiresAt: time.UnixMilli(1700000000000), Why: "Es una venta en persona: hay que aceptarla en Wallapop."},
		{ID: "offer-3", Status: "expired", BuyerID: "buyer-1", ItemID: "item-9", Why: "La oferta ya no está pendiente."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestOfferByID(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status int
		body   string
		wantOK bool
		want   error
	}{
		"found":          {200, `{"id":"offer-1","status":{"request":"accepted"}}`, true, nil},
		"gone":           {404, `{}`, false, ErrNotFound},
		"without id":     {200, `{"status":{"request":"pending"}}`, false, nil},
		"without status": {200, `{"id":"offer-1"}`, false, nil},
		"a list":         {200, `[]`, false, nil},
		"empty":          {200, ``, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v3/delivery/seller/requests/offer-1" {
					t.Errorf("called %s", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			offer, err := newTestClient(srv.URL, &fakeSession{access: "tok"}).Offer(context.Background(), "offer-1")
			if (err == nil) != tc.wantOK || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("got %+v, %v", offer, err)
			}
		})
	}
}

// The calls that change something, against a server that records them.
func TestWrites(t *testing.T) {
	t.Parallel()
	shipped := Offer{ID: "offer-1", Acceptable: true, DropOffMode: "MODE", Carrier: "carrier"}
	for name, tc := range map[string]struct {
		call func(*Client) error
		want string
	}{
		"reserve":   {func(c *Client) error { return c.Reserve(context.Background(), "a/b", true) }, `PUT /api/v3/items/a%2Fb/reserve {"reserved":true}`},
		"unreserve": {func(c *Client) error { return c.Reserve(context.Background(), "a", false) }, `PUT /api/v3/items/a/reserve {"reserved":false}`},
		"delete":    {func(c *Client) error { return c.DeleteItem(context.Background(), "a") }, `DELETE /api/v3/items/a `},
		"reject":    {func(c *Client) error { return c.RejectOffer(context.Background(), "o") }, `PATCH /api/v3/delivery/seller/requests/o {"status":"rejected"}`},
		"accept": {func(c *Client) error { return c.AcceptOffer(context.Background(), shipped) },
			`POST /api/v3/delivery/seller/requests/offer-1/accept {"drop_off_mode":"MODE","carrier":"carrier","transaction_id":"` + uuidFrom("accept offer-1") + `"}`},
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

func TestWritesRefusedBeforeCalling(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("called %s %s", r.Method, r.URL)
	}))
	defer srv.Close()
	client := newTestClient(srv.URL, &fakeSession{access: "tok"})
	ctx := context.Background()

	if client.DeleteItem(ctx, "") == nil || client.Reserve(ctx, "", true) == nil || client.RejectOffer(ctx, "") == nil {
		t.Error("an empty id was accepted")
	}
	for _, offer := range []Offer{
		{ID: "o", DropOffMode: "MODE", Carrier: "carrier"},
		{ID: "o", Acceptable: true, Carrier: "carrier"},
		{ID: "o", Acceptable: true, DropOffMode: "MODE"},
	} {
		if err := client.AcceptOffer(ctx, offer); !errors.Is(err, ErrNotAcceptable) {
			t.Errorf("%+v: got %v", offer, err)
		}
	}
}

func TestLooseTime(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]time.Time{
		``:                           {},
		`null`:                       {},
		`"soon"`:                     {},
		`{}`:                         {},
		`1700000000000`:              time.UnixMilli(1700000000000),
		`"2026-12-30T10:00:00.000Z"`: time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC),
	} {
		if got := looseTime(json.RawMessage(raw)); !got.Equal(want) {
			t.Errorf("%s: got %v, want %v", raw, got, want)
		}
	}
}
