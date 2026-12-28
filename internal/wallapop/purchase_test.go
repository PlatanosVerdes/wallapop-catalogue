package wallapop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestPurchases(t *testing.T) {
	t.Parallel()
	client := serveFixture(t, "purchases.json", func(r *http.Request) {
		if got := r.URL.RequestURI(); got != "/api/v3/delivery/seller/requests?buyer_user_hash=buyer-1&item_hash=item-9" {
			t.Errorf("called %s", got)
		}
	})
	got, err := client.Purchases(context.Background(), "buyer-1", "item-9")
	if err != nil {
		t.Fatal(err)
	}

	want := []Purchase{
		{ID: "offer-1", Status: "pending", Amount: Price{140.5, "EUR"}, BuyerID: "buyer-1", ItemID: "item-1", Items: 1,
			ExpiresAt: time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)},
		{ID: "offer-2", Status: "pending", Amount: Price{130, "EUR"}, BuyerID: "buyer-1", ItemID: "item-2",
			ExpiresAt: time.UnixMilli(1700000000000)},
		{ID: "offer-3", Status: "expired", BuyerID: "buyer-1", ItemID: "item-9", Items: 2, Bundle: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestAnOddPurchaseIsAnError(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"without id":     `[{"status":{"request":"pending"}}]`,
		"without status": `[{"id":"purchase-1"}]`,
		"no list":        `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(body)) }))
			defer srv.Close()
			if got, err := newTestClient(srv.URL, &fakeSession{access: "tok"}).Purchases(context.Background(), "b", "i"); err == nil {
				t.Errorf("read %+v", got)
			}
		})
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
