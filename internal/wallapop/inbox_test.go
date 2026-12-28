package wallapop

import (
	"context"
	"encoding/json"
	"io"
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

	got, err := client.Inbox(context.Background(), "page-2", 5)
	if err != nil {
		t.Fatal(err)
	}
	if got.Next != "page-3" || len(got.Conversations) != 3 {
		t.Fatalf("next %q, %d conversations", got.Next, len(got.Conversations))
	}

	conv := got.Conversations[0]
	messages := conv.Messages
	conv.Messages = nil
	want := Conversation{
		ID: "conv-1", SelfID: "me-1", With: "Ana P.", WithID: "buyer-1", BuyerID: "buyer-1", ItemID: "item-1",
		Item: "Lamp", ItemSlug: "lamp-1", Price: Price{Amount: 150, Currency: "EUR"}, Mine: true, Channel: "chat.1",
	}
	if !reflect.DeepEqual(conv, want) {
		t.Errorf("got  %+v\nwant %+v", conv, want)
	}

	wantMessages := []ChatMessage{
		{ID: "m3", Kind: "delivery_generic", Text: "Ana ha hecho una oferta de 140,00€.", At: time.UnixMilli(1700000003000), OfferURL: "https://wallapop.com/app/chat/offer/offer-1"},
		{ID: "m2", Mine: true, Kind: "text", Text: "Sí", At: time.UnixMilli(1700000002000)},
		{ID: "m0", Kind: "delivery_generic", Text: "Entregado", At: time.UnixMilli(1700000000000)},
	}
	if !reflect.DeepEqual(messages, wantMessages) {
		t.Errorf("got  %+v\nwant %+v", messages, wantMessages)
	}

	bare := Conversation{ID: "conv-2", SelfID: "me-1", BuyerID: "buyer-2", Mine: true, Channel: "chat.2"}
	if !reflect.DeepEqual(got.Conversations[1], bare) {
		t.Errorf("a sale without its item came as %+v", got.Conversations[1])
	}
	numbers := Conversation{ID: "33", SelfID: "me-1", WithID: "44", BuyerID: "me-1", Item: "Bike", Messages: []ChatMessage{{ID: "55", Kind: "text", Text: "ok", At: time.UnixMilli(1700000000000)}}}
	if !reflect.DeepEqual(got.Conversations[2], numbers) {
		t.Errorf("a purchase with numeric ids came as %+v", got.Conversations[2])
	}

	unreadable := []Unreadable{
		{ConversationID: "conv-1", MessageID: "m1"},
		{ConversationID: "33", MessageID: "56"},
		{ConversationID: "33"},
		{ConversationID: "conv-4"},
		{},
		{},
	}
	if !reflect.DeepEqual(got.Unreadable, unreadable) {
		t.Errorf("unreadable %+v", got.Unreadable)
	}
}

func TestAMessageWithoutAUsableDateIsUnreadable(t *testing.T) {
	t.Parallel()
	for name, date := range map[string]string{
		"absent":  `"sent_at":1700000000000`,
		"null":    `"timestamp":null`,
		"zero":    `"timestamp":0`,
		"below 0": `"timestamp":-1`,
		"text":    `"timestamp":"2026-12-01T10:00:00Z"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var raw inboxConversation
			if err := json.Unmarshal([]byte(`{"hash":"c","messages":{"messages":[{"id":"m","type":"text","text":"x",`+date+`}]}}`), &raw); err != nil {
				t.Fatal(err)
			}
			conv, unreadable := raw.conversation("me")
			if len(conv.Messages) != 0 || !reflect.DeepEqual(unreadable, []Unreadable{{ConversationID: "c", MessageID: "m"}}) {
				t.Errorf("read %+v and not %+v", conv.Messages, unreadable)
			}
		})
	}
}

func TestInboxWithoutItsUserSellsNothing(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"conversations":[{"hash":"conv-1"}]}`)
	}))
	defer srv.Close()
	got, err := newTestClient(srv.URL, &fakeSession{access: "tok"}).Inbox(context.Background(), "", 1)
	if err != nil || len(got.Conversations) != 1 || got.Conversations[0].Mine {
		t.Fatalf("got %+v, %v", got, err)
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
