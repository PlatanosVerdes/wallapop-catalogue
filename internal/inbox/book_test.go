package inbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

func openBook(t *testing.T, dir string) *Book {
	t.Helper()
	b, err := OpenBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTheBookSurvivesARestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	b := openBook(t, dir)
	chat := wallapop.Conversation{ID: "c", With: "Ana", Messages: []wallapop.ChatMessage{{Text: "private"}}}
	if err := b.Tie(Link{Message: 7, Account: "north", Chat: chat, Offer: &wallapop.Offer{ID: "o"}}); err != nil {
		t.Fatal(err)
	}
	if taken, err := b.Take(Reply{Message: 9, Chat: chat, Text: "hi", State: Queued}); !taken || err != nil {
		t.Fatalf("not taken: %v", err)
	}
	if err := b.Move(9, Queued, Sending); err != nil {
		t.Fatal(err)
	}

	b = openBook(t, dir)
	link, ok := b.Find(7)
	if !ok || link.Account != "north" || link.Chat.With != "Ana" || link.Offer == nil || link.Chat.Messages != nil {
		t.Errorf("the link came back as %+v", link)
	}
	if taken, _ := b.Take(Reply{Message: 9, State: Queued}); taken {
		t.Error("the same message was taken twice")
	}
	if left := b.Unfinished(); len(left) != 1 || left[0].Text != "hi" {
		t.Errorf("unfinished: %+v", left)
	}
	if err := b.Settle(9, Sent, "sent"); err != nil {
		t.Fatal(err)
	}
	if err := b.Move(9, Sending, Failed); !errors.Is(err, ErrNotThere) {
		t.Errorf("a settled reply moved: %v", err)
	}
	b = openBook(t, dir)
	if left := b.Untold(); len(left) != 1 || left[0].Text != "hi" || left[0].Outcome != "sent" || len(b.Unfinished()) != 0 {
		t.Errorf("untold: %+v", left)
	}
	if err := b.Told(9, 12); err != nil || len(b.Untold()) != 0 {
		t.Errorf("a told reply is still to be told: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, "chat.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file is readable by others: %v %v", info.Mode(), err)
	}
}

func TestTheBookStaysSmall(t *testing.T) {
	t.Parallel()
	b := openBook(t, t.TempDir())
	for i := range linksKept + 5 {
		b.Links = append(b.Links, Link{Message: int64(i)})
	}
	for i := range repliesKept + 5 {
		b.Replies = append(b.Replies, Reply{Message: int64(i)})
	}
	if err := b.Tie(Link{Message: 9999}); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Find(9999); !ok || len(b.Links) != linksKept || len(b.Replies) != repliesKept {
		t.Errorf("kept %d links and %d replies", len(b.Links), len(b.Replies))
	}
}

func TestALostBookStartsAnew(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "chat.json")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := OpenBook(dir)
	if err == nil {
		t.Error("the loss was not reported")
	}
	if err := b.Tie(Link{Message: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".unreadable"); err != nil {
		t.Error(err)
	}
	if _, ok := openBook(t, dir).Find(1); !ok {
		t.Error("the new book was not saved")
	}
}

// What has happened is not undone because the disk is full.
func TestAnOutcomeThatCannotBeSavedIsRemembered(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	b := openBook(t, dir)
	if _, err := b.Take(Reply{Message: 1, State: Sending}); err != nil {
		t.Fatal(err)
	}
	b.path = filepath.Join(dir, "gone", "chat.json")
	if b.Settle(1, Sent, "sent") == nil {
		t.Fatal("it was saved nowhere")
	}
	if left := b.Untold(); len(left) != 1 || left[0].State != Sent {
		t.Errorf("untold: %+v", left)
	}
}

func TestAReplyThatCannotBeSavedIsNotTaken(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "gone")
	b := openBook(t, dir)
	for range 2 {
		if taken, err := b.Take(Reply{Message: 1, State: Queued}); taken || err == nil {
			t.Fatal(fmt.Sprint("taken without being on disk: ", err))
		}
	}
}
