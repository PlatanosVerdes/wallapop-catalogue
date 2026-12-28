package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
)

func get(t *testing.T, h *Health) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("the body is not JSON: %v (%s)", err, rec.Body.String())
	}
	return rec.Code, body
}

func one(dir string, store *session.Store) []*account.Account {
	return []*account.Account{{Dir: dir, Store: store}}
}

func first(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	list, _ := body["accounts"].([]any)
	if len(list) == 0 {
		t.Fatalf("no accounts in %v", body)
	}
	return list[0].(map[string]any)
}

func TestHealthTakesTheWorstAccount(t *testing.T) {
	accounts, err := account.Open(t.TempDir(), []string{"north", "south", "west"})
	if err != nil {
		t.Fatal(err)
	}
	for i, left := range []time.Duration{20 * 24 * time.Hour, -time.Hour, 12 * time.Hour} {
		sess := session.New("a.b.c.d.e")
		sess.Expires = time.Now().Add(left)
		if err := accounts[i].Store.Save(sess); err != nil {
			t.Fatal(err)
		}
	}
	_, body := get(t, &Health{Accounts: accounts, WarnBefore: 72 * time.Hour})
	if body["status"] != "down" {
		t.Errorf("status is %q, expected down", body["status"])
	}
	if got := first(t, body); got["account"] != "north" || got["status"] != "ok" {
		t.Errorf("the healthy account reads %v", got)
	}
}

func TestHealthAnswers200WithNoSession(t *testing.T) {
	dir := t.TempDir()
	code, body := get(t, &Health{Version: "test", Accounts: one(dir, session.NewStore(dir))})

	if code != http.StatusOK {
		t.Fatalf("answered %d, expected 200 while the process is alive", code)
	}
	if body["status"] != "down" {
		t.Errorf("status is %q, expected down", body["status"])
	}
}

func TestHealthReportsTheSession(t *testing.T) {
	dir := t.TempDir()
	store := session.NewStore(dir)
	sess := session.New("a.b.c.d.e")
	sess.Expires = time.Now().Add(20 * 24 * time.Hour)
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}

	code, body := get(t, &Health{Version: "test", Accounts: one(dir, store), WarnBefore: 72 * time.Hour})
	if code != http.StatusOK {
		t.Fatalf("answered %d", code)
	}
	if body["status"] != "ok" {
		t.Errorf("status is %q, expected ok", body["status"])
	}
	if days, _ := first(t, body)["renewable_days_left"].(float64); days < 19 || days > 20 {
		t.Errorf("renewable_days_left is %v, expected about 20", first(t, body)["renewable_days_left"])
	}
}

func TestHealthWarnsOnAnExpiringSession(t *testing.T) {
	dir := t.TempDir()
	store := session.NewStore(dir)
	sess := session.New("a.b.c.d.e")
	sess.Expires = time.Now().Add(12 * time.Hour)
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}

	_, body := get(t, &Health{Accounts: one(dir, store), WarnBefore: 72 * time.Hour})
	if body["status"] != "warn" {
		t.Errorf("status is %q, expected warn", body["status"])
	}
}

func TestHealthKeepsTheSpecificReason(t *testing.T) {
	dir := t.TempDir()
	if err := reactivate.SaveResult(dir, reactivate.Result{Error: "boom", NeedsHuman: true}); err != nil {
		t.Fatal(err)
	}

	_, body := get(t, &Health{Accounts: one(dir, session.NewStore(dir))})
	if body["status"] != "down" {
		t.Errorf("status is %q, expected down", body["status"])
	}
	if got, _ := first(t, body)["session"].(string); !strings.Contains(got, "no session imported") {
		t.Errorf("session reads %q, expected the session's own reason", got)
	}
}

func TestHealthReportsAPassThatNeedsAHuman(t *testing.T) {
	dir := t.TempDir()
	store := session.NewStore(dir)
	sess := session.New("a.b.c.d.e")
	sess.Expires = time.Now().Add(20 * 24 * time.Hour)
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	if err := reactivate.SaveResult(dir, reactivate.Result{Error: "rejected", NeedsHuman: true}); err != nil {
		t.Fatal(err)
	}

	_, body := get(t, &Health{Accounts: one(dir, store), WarnBefore: 72 * time.Hour})
	if body["status"] != "down" {
		t.Errorf("status is %q, expected down", body["status"])
	}
	if got, _ := first(t, body)["session"].(string); !strings.Contains(got, "rejected") {
		t.Errorf("session reads %q, expected the pass error", got)
	}
}

func TestHealthCarriesTheLastRun(t *testing.T) {
	dir := t.TempDir()
	store := session.NewStore(dir)
	if err := store.Save(session.New("a.b.c.d.e")); err != nil {
		t.Fatal(err)
	}
	if err := reactivate.SaveResult(dir, reactivate.Result{Catalogue: 11, Expired: 9}); err != nil {
		t.Fatal(err)
	}

	_, body := get(t, &Health{Accounts: one(dir, store)})
	last, ok := first(t, body)["last_run"].(map[string]any)
	if !ok {
		t.Fatalf("no last_run in %v", body)
	}
	if last["catalogue"] != 11.0 || last["expired"] != 9.0 {
		t.Errorf("last_run came back as %v", last)
	}
}

func TestHealthTellsAboutTheInbox(t *testing.T) {
	dir := t.TempDir()
	store := session.NewStore(dir)
	if err := store.Save(session.New("a.b.c.d.e")); err != nil {
		t.Fatal(err)
	}
	read := time.Now()
	for failures, want := range map[int]string{0: "ok", inboxWarnAfter - 1: "ok", inboxWarnAfter: "warn"} {
		status := inbox.Status{LastRead: read, Failures: failures, Problem: "why"}
		code, body := get(t, &Health{Accounts: one(dir, store), Inbox: func(string) (inbox.Status, bool) { return status, true }})
		if code != http.StatusOK || body["status"] != want {
			t.Errorf("%d failures: answered %d %v, want %s", failures, code, body["status"], want)
		}
		got, _ := first(t, body)["inbox"].(map[string]any)
		if got["last_read"] != read.Format(time.RFC3339Nano) || got["problem"] != "why" {
			t.Errorf("the inbox reads %v", got)
		}
	}
}

func TestHealthIsDownWhenTheInboxIsRejected(t *testing.T) {
	dir := t.TempDir()
	store := session.NewStore(dir)
	if err := store.Save(session.New("a.b.c.d.e")); err != nil {
		t.Fatal(err)
	}
	_, body := get(t, &Health{Accounts: one(dir, store), Inbox: func(string) (inbox.Status, bool) {
		return inbox.Status{Failures: 1, Rejected: true}, true
	}})
	if got, _ := first(t, body)["session"].(string); body["status"] != "down" || !strings.Contains(got, "rejected") {
		t.Errorf("status is %v and the session reads %q", body["status"], got)
	}
}

func TestHealthWarnsWhenTheBotCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	store := session.NewStore(dir)
	if err := store.Save(session.New("a.b.c.d.e")); err != nil {
		t.Fatal(err)
	}
	for want, since := range map[string]time.Time{"ok": time.Now().Add(-time.Minute), "warn": time.Now().Add(-5 * time.Minute)} {
		_, body := get(t, &Health{Accounts: one(dir, store), BotFailing: func() time.Time { return since }})
		if body["status"] != want || (body["bot_failing_since"] != nil) != (want == "warn") {
			t.Errorf("failing since %v it reads %v", since, body)
		}
	}
}
