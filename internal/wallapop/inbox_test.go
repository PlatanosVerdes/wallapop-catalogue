package wallapop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func serveFixture(t *testing.T, name string, check func(*http.Request)) *Client {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		check(r)
		w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	return newTestClient(srv.URL, &fakeSession{access: "tok"})
}

func TestInbox(t *testing.T) {
	t.Parallel()
	client := serveFixture(t, "inbox.json", func(r *http.Request) {
		if got := r.URL.RequestURI(); got != "/bff/messaging/inbox?from=page-2&max_messages=5&page_size=30" {
			t.Errorf("called %s", got)
		}
	})

	list, next, err := client.Inbox(context.Background(), "page-2", 5)
	if err != nil {
		t.Fatal(err)
	}
	if next != "page-3" || len(list) != 2 {
		t.Fatalf("next %q, %d conversations", next, len(list))
	}

	conv := list[0]
	messages := conv.Messages
	conv.Messages = nil
	want := Conversation{
		ID: "conv-1", With: "Ana P.", WithID: "buyer-1", BuyerID: "buyer-1", ItemID: "item-1",
		Item: "Lamp", ItemSlug: "lamp-1", Price: Price{Amount: 150, Currency: "EUR"}, Mine: true, Unread: 2, Channel: "chat.1",
	}
	if !reflect.DeepEqual(conv, want) {
		t.Errorf("got  %+v\nwant %+v", conv, want)
	}

	wantMessages := []ChatMessage{
		{ID: "m3", Kind: "delivery_generic", Text: "Ana ha hecho una oferta de 140,00€.", At: time.UnixMilli(1700000003000), OfferURL: "https://wallapop.com/app/chat/offer/offer-1"},
		{ID: "m2", Mine: true, Kind: "text", Text: "Sí", At: time.UnixMilli(1700000002000)},
		{ID: "m1", Kind: "text", Text: "¿Disponible?"},
		{ID: "m0", Kind: "delivery_generic", Text: "Entregado", At: time.UnixMilli(1700000000000)},
	}
	if !reflect.DeepEqual(messages, wantMessages) {
		t.Errorf("got  %+v\nwant %+v", messages, wantMessages)
	}

	if bare := list[1]; bare.ID != "conv-2" || bare.Mine || bare.With != "" || len(bare.Messages) != 0 {
		t.Errorf("a conversation with missing fields came as %+v", bare)
	}
}

func TestOfferLink(t *testing.T) {
	t.Parallel()
	const link = "https://wallapop.com/app/chat/offer/1"
	for name, tc := range map[string]struct{ payload, want string }{
		"absent":           {``, ""},
		"null":             {`null`, ""},
		"empty":            {`""`, ""},
		"not json inside":  {`"hello"`, ""},
		"not a string":     {`{"buttons":[]}`, ""},
		"no buttons":       {`"{}"`, ""},
		"another button":   {`"{\"buttons\":[{\"action\":\"https://wallapop.com/app/chat\"}]}"`, ""},
		"the second one":   {`"{\"buttons\":[{\"action\":\"x\"},{\"action\":\"` + link + `\"}]}"`, link},
		"buttons mistyped": {`"{\"buttons\":3}"`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := offerLink([]byte(tc.payload)); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
