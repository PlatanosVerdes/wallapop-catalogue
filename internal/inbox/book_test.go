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
	if err := b.Tie(Link{Message: 7, Account: "north", Chat: chat, Deal: Deal{Offer: wallapop.Offer{ID: "o"}}}); err != nil {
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
	if !ok || link.Account != "north" || link.Chat.With != "Ana" || link.Deal.Offer.ID != "o" || link.Chat.Messages != nil {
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

func TestTheBookIsOnlyWrittenWhenItChanges(t *testing.T) {
	t.Parallel()
	b := openBook(t, t.TempDir())
	link := Link{Message: 1, Live: true, Talk: []Line{{Text: "hi"}}}
	if err := b.Tie(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(b.path); err != nil {
		t.Fatal(err)
	}
	if err := b.Tie(link); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the same was written again: %v", err)
	}
	b.path = filepath.Join(b.path, "gone", "chat.json")
	link.Earlier = true
	if b.Tie(link) == nil || b.Tie(link) == nil {
		t.Error("a write that failed was not tried again")
	}
}

func TestOldCardsLoseTheirText(t *testing.T) {
	t.Parallel()
	b := openBook(t, t.TempDir())
	if _, err := b.Take(Reply{Message: 1, Card: 1001, State: Failed}); err != nil {
		t.Fatal(err)
	}
	for i := range int64(textsKept + 3) {
		if err := b.Tie(Link{Message: 1000 + i, Account: "a", Chat: wallapop.Conversation{ID: fmt.Sprint(i)}, Live: true, Talk: []Line{{Text: "hi"}}}); err != nil {
			t.Fatal(err)
		}
	}
	for id, texts := range map[int64]int{1000: 0, 1001: 1, 1002: 0, 1003: 1} {
		if l, ok := b.Card(id); !ok || len(l.Talk) != texts || l.Earlier == (texts == 1) {
			t.Errorf("card %d is %+v", id, l)
		}
	}
	if got := b.Talks("a", "0"); len(got) != 1 {
		t.Errorf("the oldest conversation has %d cards", len(got))
	}
	if got := b.Conversations(2, func(string) bool { return true }); len(got) != 2 || got[0].Chat.ID != fmt.Sprint(textsKept+2) {
		t.Errorf("the latest are %+v", got)
	}
}

func TestAnOfferIsAnsweredOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	b, err := OpenBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Tie(Link{Message: 7, Account: "north", Deal: Deal{Offer: wallapop.Offer{ID: "o"}, Outcome: "old", Question: "q"}}); err != nil {
		t.Fatal(err)
	}
	if err := b.Tie(Link{Message: 8, Account: "north", Text: "a sale"}); err != nil {
		t.Fatal(err)
	}
	for _, question := range []string{"", "another"} {
		if err := b.StartAnswer(7, question); !errors.Is(err, ErrNotThere) {
			t.Errorf("the question %q was answered: %v", question, err)
		}
	}
	if err := b.StartAnswer(7, "q"); err != nil {
		t.Fatal(err)
	}
	for _, message := range []int64{7, 8, 9} {
		if err := b.StartAnswer(message, "q"); !errors.Is(err, ErrNotThere) {
			t.Errorf("%d was answered: %v", message, err)
		}
	}
	if b, err = OpenBook(dir); err != nil {
		t.Fatal(err)
	}
	if link, ok := b.Offer("north", "o"); !ok || link.Deal.State != DealAnswering || link.Deal.Outcome != "" || link.Deal.Question != "" {
		t.Errorf("after a restart it is %+v", link)
	}
	if _, ok := b.Offer("south", "o"); ok {
		t.Error("the offer is of another account")
	}
}
