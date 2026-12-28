package wallapop

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestItemActions(t *testing.T) {
	t.Parallel()
	client := serveFixture(t, "actions.json", func(r *http.Request) {
		if got := r.Method + " " + r.URL.RequestURI(); got != "GET /api/v3/items/item-1/actions-allowed" {
			t.Errorf("called %s", got)
		}
	})
	got, err := client.ItemActions(context.Background(), "item-1")
	if err != nil || !reflect.DeepEqual(got, Actions{"edit": true, "delete": true, "reserve": false, "inactivate": false}) {
		t.Fatalf("got %v, %v", got, err)
	}
	if !got.Refused(ActionReserve) || got.Refused(ActionDelete) || got.Refused("unheard of") || got.Locked() {
		t.Errorf("read wrong: %v", got)
	}
	if Actions(nil).Locked() || Actions(nil).Refused(ActionDelete) || !(Actions{"edit": false, "share": true}).Locked() {
		t.Error("not knowing is taken for a refusal, or the other way round")
	}
}

func TestActivateItem(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if got := r.Method + " " + r.URL.Path + " " + string(body); got != "PUT /api/v3/items/item-1/activate {}" {
			t.Errorf("called %s", got)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	client := newTestClient(srv.URL, &fakeSession{access: "tok"})
	if err := client.ActivateItem(context.Background(), "item-1"); err != nil {
		t.Fatal(err)
	}
	if err := client.ActivateItem(context.Background(), ""); err == nil {
		t.Error("an empty id was accepted")
	}
}

func TestInactive(t *testing.T) {
	t.Parallel()
	for status, want := range map[string]bool{"": false, "allowed": false, "pending": false, "listing_limit_exceeded": true, "listing_quota_exceeded": true} {
		if got := (Item{LimitStatus: status}).Inactive(); got != want {
			t.Errorf("%q reads %v", status, got)
		}
	}
}
