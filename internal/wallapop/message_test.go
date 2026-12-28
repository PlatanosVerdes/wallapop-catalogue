package wallapop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

const chatToken = "p0+tok/en=="

var testConversation = Conversation{ID: "conv-1", SelfID: "me-1", WithID: "buyer-1", Channel: "chat/1.a"}

// chatServer stands in for the API and for PubNub; publish handles the latter.
func chatServer(t *testing.T, publish http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == PathMe:
			fmt.Fprint(w, `{"id":"me-1","micro_name":"M."}`)
		case r.URL.Path == PathChatToken:
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"channels":["inbox.me-1"],"token":%q}`, chatToken)
		case strings.HasPrefix(r.URL.Path, "/publish/"):
			publish(w, r)
		default:
			t.Errorf("unexpected call to %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return newTestClient(srv.URL, &fakeSession{access: "tok"})
}

func TestSendMessageOnTheWire(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"plain":     "hola",
		"accents":   "¿Está disponible, señor?",
		"emoji":     "👍🏽 vale",
		"slashes":   "1/2 a\\b ../x",
		"quotes":    `"hoy" o 'mañana'`,
		"newlines":  "uno\ndos\r\n\ttres",
		"symbols":   "50+5 = 55 & 100% ? # <b> ~ * ( ) !",
		"encoded":   "%2F %20 +",
		"separator": "a\u2028b",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			client := chatServer(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodGet {
					t.Errorf("method %s", r.Method)
				}
				if strings.Contains(r.RequestURI, "+") {
					t.Errorf("a raw + in %s", r.RequestURI)
				}
				if r.Header.Get("Authorization") != "" || r.Header.Get("X-DeviceId") != "" {
					t.Error("Wallapop's own headers were sent to the chat")
				}

				parts := strings.Split(r.URL.EscapedPath(), "/")
				if len(parts) != 8 {
					t.Fatalf("the path has %d parts: %s", len(parts), r.URL.EscapedPath())
				}
				if got := strings.Join(parts[:7], "/"); got != "/publish/"+pubnubPublishKey+"/"+pubnubSubscribeKey+"/0/chat%2F1.a/0" {
					t.Errorf("path %s", got)
				}

				var message struct {
					ID      string
					Payload struct{ Text string }
				}
				if err := json.Unmarshal([]byte(strings.SplitN(r.URL.Path, "/0/chat/1.a/0/", 2)[1]), &message); err != nil {
					t.Fatal(err)
				}
				if message.Payload.Text != text {
					t.Errorf("text %q, want %q", message.Payload.Text, text)
				}
				if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(message.ID) {
					t.Errorf("id %q", message.ID)
				}

				query := r.URL.Query()
				wantMeta := `{"type":"text","sender":{"platform":{"app_version":"8.3485.0","os_version":"0"}},"to_user_hash":"buyer-1","from_user_hash":"me-1","conversation_hash":"conv-1"}`
				for key, want := range map[string]string{"meta": wantMeta, "uuid": "me-1", "auth": chatToken, "pnsdk": pubnubSDK} {
					if got := query.Get(key); got != want {
						t.Errorf("%s = %s, want %s", key, got, want)
					}
				}
				fmt.Fprint(w, `[1,"Sent","17000000000000000"]`)
			})
			if err := client.SendMessage(context.Background(), testConversation, text); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Errorf("published %d times", calls)
			}
		})
	}
}

func TestSendMessageFailures(t *testing.T) {
	t.Parallel()
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
	for name, tc := range map[string]struct {
		publish http.HandlerFunc
		unknown bool
	}{
		"refused":              {answer(200, `[0,"Message Too Large","17000000000000000"]`), false},
		"forbidden":            {answer(403, `{"message":"Forbidden","status":403}`), true},
		"too long a URL":       {answer(414, ``), false},
		"server error":         {answer(503, ``), true},
		"empty answer":         {answer(200, ``), true},
		"not a list":           {answer(200, `{"status":200}`), true},
		"no timetoken":         {answer(200, `[1,"Sent",""]`), true},
		"two fields":           {answer(200, `[1,"Sent"]`), true},
		"another word":         {answer(200, `[1,"Queued","17000000000000000"]`), true},
		"the connection broke": {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, true},
		"no answer in time":    {func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			calls := make(chan struct{}, 10)
			client := chatServer(t, func(w http.ResponseWriter, r *http.Request) {
				calls <- struct{}{}
				tc.publish(w, r)
			})
			client.Publisher.Timeout = 500 * time.Millisecond

			err := client.SendMessage(context.Background(), testConversation, "very private")
			if err == nil {
				t.Fatal("expected an error")
			}
			if got := errors.Is(err, ErrOutcomeUnknown); got != tc.unknown {
				t.Errorf("unknown = %v: %v", got, err)
			}
			if errors.Is(err, ErrUnauthorized) {
				t.Errorf("the session looks dead: %v", err)
			}
			for _, secret := range []string{"p0", "private", "/publish/"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("the error carries %q: %v", secret, err)
				}
			}
			if len(calls) != 1 {
				t.Errorf("published %d times", len(calls))
			}
		})
	}
}

func TestSendMessageUnreachableChatIsNotUnknown(t *testing.T) {
	t.Parallel()
	client := chatServer(t, nil)
	closed := httptest.NewServer(nil)
	closed.Close()
	client.PubNubURL = closed.URL

	err := client.SendMessage(context.Background(), testConversation, "hola")
	if err == nil || errors.Is(err, ErrOutcomeUnknown) || strings.Contains(err.Error(), "/publish/") {
		t.Fatalf("got %v", err)
	}
}

func TestSendMessageOnlyFromTheUserOfTheConversation(t *testing.T) {
	t.Parallel()
	for name, self := range map[string]string{"another user": "me-2", "not known": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := chatServer(t, func(http.ResponseWriter, *http.Request) { t.Error("published") })
			conv := testConversation
			conv.SelfID = self
			if err := client.SendMessage(context.Background(), conv, "hola"); !errors.Is(err, ErrOtherUser) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestSendMessageNeedsEverything(t *testing.T) {
	t.Parallel()
	full := testConversation
	for name, tc := range map[string]struct {
		conv      func(*Conversation)
		text      string
		me, token string
	}{
		"no text":      {text: " \n", me: `{"id":"me-1"}`, token: `{"token":"t"}`},
		"no id":        {conv: func(c *Conversation) { c.ID = "" }, text: "x", me: `{"id":"me-1"}`, token: `{"token":"t"}`},
		"no channel":   {conv: func(c *Conversation) { c.Channel = "" }, text: "x", me: `{"id":"me-1"}`, token: `{"token":"t"}`},
		"no recipient": {conv: func(c *Conversation) { c.WithID = "" }, text: "x", me: `{"id":"me-1"}`, token: `{"token":"t"}`},
		"no user id":   {text: "x", me: `{}`, token: `{"token":"t"}`},
		"no token":     {text: "x", me: `{"id":"me-1"}`, token: `{}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case PathMe:
					fmt.Fprint(w, tc.me)
				case PathChatToken:
					fmt.Fprint(w, tc.token)
				default:
					t.Errorf("published: %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			conv := full
			if tc.conv != nil {
				tc.conv(&conv)
			}
			err := newTestClient(srv.URL, &fakeSession{access: "tok"}).SendMessage(context.Background(), conv, tc.text)
			if err == nil || errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
