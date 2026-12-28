package telegram

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEnabled(t *testing.T) {
	if New("", "").Enabled() {
		t.Error("a bot with no token reported itself ready")
	}
	if New("token", "").Enabled() {
		t.Error("a bot with no chat reported itself ready")
	}
	if !New("token", "chat").Enabled() {
		t.Error("a configured bot reported itself unusable")
	}
}

func TestNothingIsSentWithoutAToken(t *testing.T) {
	if err := New("", "").Text(context.Background(), "y", nil); err != nil {
		t.Errorf("an unconfigured bot returned an error instead of staying quiet: %v", err)
	}
}

func TestEscape(t *testing.T) {
	if got := Escape(`Kallax <b>barata</b> & buena`); got != "Kallax &lt;b&gt;barata&lt;/b&gt; &amp; buena" {
		t.Errorf("escaped to %q", got)
	}
}

func TestErrorsDoNotCarryTheToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusForbidden)
	}))
	defer srv.Close()

	bot := New("secret-token", "chat")
	bot.APIURL = srv.URL + "/bot"
	err := bot.Text(context.Background(), "hola", nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("the error carries the token: %v", err)
	}
}

func TestTransportErrorsDoNotCarryTheToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.Close()

	bot := New("secret-token", "chat")
	bot.APIURL = srv.URL + "/bot"
	for name, err := range map[string]error{
		"sendMessage": bot.Text(context.Background(), "hola", nil),
		"getUpdates":  func() error { _, err := bot.Updates(context.Background(), 0); return err }(),
	} {
		if err == nil {
			t.Fatalf("%s: expected an error", name)
		}
		if strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("%s: the error carries the token: %v", name, err)
		}
	}
}

func TestCut(t *testing.T) {
	for _, tc := range []struct {
		in    string
		limit int
		want  string
	}{
		{"short", 5, "short"},
		{"longer", 5, "long…"},
		{"ñandú", 4, "ñan…"},
		{"😀😀😀", 5, "😀😀…"},
		{"😀😀😀", 4, "😀…"},
	} {
		if got := Cut(tc.in, tc.limit); got != tc.want {
			t.Errorf("Cut(%q, %d) = %q, want %q", tc.in, tc.limit, got, tc.want)
		}
	}
}

func TestARefusedMessageIsToldApart(t *testing.T) {
	for status, want := range map[int]bool{http.StatusBadRequest: true, http.StatusForbidden: false, http.StatusTooManyRequests: false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		bot := New("token", "chat")
		bot.APIURL = srv.URL + "/bot"
		if _, err := bot.Send(context.Background(), "x", nil); err == nil || errors.Is(err, ErrRefused) != want {
			t.Errorf("%d came back as %v", status, err)
		}
		srv.Close()
	}
}

func TestCapitals(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"":                                     "",
		"no lo puedo guardar: open /x: él. sí": "No lo puedo guardar: Open /x: Él. Sí",
		"answered 500 by es.wallapop.com":      "Answered 500 by es.wallapop.com",
		"A 9: 30":                              "A 9: 30",
	} {
		if got := Capitals(text); got != want {
			t.Errorf("%q becomes %q, want %q", text, got, want)
		}
	}
}
