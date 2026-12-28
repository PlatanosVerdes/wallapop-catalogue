package main

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const (
	// cardMessages is how many messages a card shows, unless more of them are new.
	cardMessages = 6
)

// entry is one message in a card, either from Wallapop or a reply with its state.
type entry struct {
	line  inbox.Line
	reply *inbox.Reply
}

func (e entry) at() time.Time {
	if e.reply != nil {
		return e.reply.At
	}
	return e.line.At
}

// must is what never gives way to newer messages.
func (e entry) must() bool {
	if e.reply != nil {
		return e.reply.State != inbox.Sent || !e.reply.Told
	}
	return e.line.New
}

func entriesOf(link inbox.Link, answers []inbox.Reply) []entry {
	var entries []entry
	for _, line := range link.Talk {
		entries = append(entries, entry{line: line})
	}
	for _, r := range answers {
		if !r.Apart {
			entries = append(entries, entry{reply: &r})
		}
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return a.at().Compare(b.at()) })
	return entries
}

// exchange writes the messages of a card, each speaker's together.
func exchange(who string, entries []entry) string {
	lastCut := -1
	for i, e := range entries {
		if e.line.Cut {
			lastCut = i
		}
	}
	text := ""
	for i, e := range entries {
		if e.reply != nil {
			text += answerBlock(*e.reply)
			continue
		}
		follows := i > 0 && entries[i-1].reply == nil && entries[i-1].line.Mine == e.line.Mine
		switch {
		case follows:
		case e.line.Mine:
			text += "\n\n↩️ <b>Tú</b>"
		case i > 0:
			text += "\n\n💬 " + bold(who)
		default:
			text += "\n"
		}
		text += "\n" + telegram.Escape(e.line.Text)
		if i == lastCut {
			text += "\n<i>Sigue en la conversación</i>"
		}
	}
	return text
}

// sendTalk replaces the card of a conversation with one that rings and has what is new.
func (b *botState) sendTalk(ctx context.Context, a *account.Account, notice inbox.Notice) error {
	b.cards.Lock()
	defer b.cards.Unlock()
	return b.replaceTalk(ctx, a, notice)
}

func (b *botState) replaceTalk(ctx context.Context, a *account.Account, notice inbox.Notice) error {
	link := inbox.Link{Account: a.Name, Chat: notice.Chat, Live: true}
	olds := b.book.Talks(link.Account, link.Chat.ID)
	var kept []inbox.Reply
	var past []int64
	for {
		var replies []inbox.Reply
		for _, old := range olds {
			replies = append(replies, b.book.Answers(old.Message)...)
			link.Message = old.Message
		}
		link.Talk, kept, past = weave(notice, replies, b.book.Written(link.Account, link.Chat.ID))
		link.Talk, link.Earlier = trim(link.Talk, notice.Full)
		if _, _, fits := b.render(link, kept); fits || len(olds) == 0 {
			break
		}
		// It stays in the chat, with the answers there is no room for.
		olds, link.Message = olds[1:], 0
	}

	id, err := b.putCard(ctx, link, kept, loudly, 0)
	if errors.Is(err, telegram.ErrRefused) {
		if len(notice.Before) > 0 {
			notice.Before, notice.Full = nil, true
			return b.replaceTalk(ctx, a, notice)
		}
		return b.tellRefused(ctx, link)
	}
	if err != nil {
		return err
	}
	for _, old := range olds[:max(0, len(olds)-1)] {
		link.Message = old.Message
		b.settleCard(context.WithoutCancel(ctx), id, link)
	}
	for _, message := range past {
		if err := b.book.Mark(message, func(r *inbox.Reply) { r.State, r.Past = inbox.Sent, true }); err != nil {
			b.log.Error("could not save where a reply is shown", "err", err)
		}
	}
	return nil
}

// claim pairs the replies of a conversation with the messages Wallapop has. Those known to be sent go
// first, or one in doubt would take the message of another with the same words.
func claim(before []wallapop.ChatMessage, written []inbox.Reply) map[int64]int {
	claimed := map[int64]int{}
	taken := map[int]bool{}
	for _, sent := range []bool{true, false} {
		for _, r := range written {
			if r.Text == "" || r.State == inbox.Failed || (r.State == inbox.Sent) != sent {
				continue
			}
			for i, m := range before {
				if m.Mine && !taken[i] && strings.TrimSpace(m.Text) == strings.TrimSpace(r.Text) && !m.At.Before(r.At.Add(-wallapop.ClockSlack)) {
					claimed[r.Message], taken[i] = i, true
					break
				}
			}
		}
	}
	return claimed
}

// weave joins what Wallapop has with the replies of the older cards. Kept are those to go on showing
// with their state, and past those that Wallapop already shows as sent.
func weave(notice inbox.Notice, replies, written []inbox.Reply) (lines []inbox.Line, kept []inbox.Reply, past []int64) {
	claimed, hidden := claim(notice.Before, written), map[int]bool{}
	for _, r := range replies {
		at, found := claimed[r.Message]
		if found && !r.Apart && r.Told && r.State.Settled() {
			past = append(past, r.Message)
			continue
		}
		if found && !r.Apart {
			hidden[at] = true
		}
		kept = append(kept, r)
	}

	for i, m := range notice.Before {
		if !hidden[i] {
			lines = append(lines, lineOf(m, bodyLimit/3))
		}
	}
	room := roomEach(notice.Messages)
	for _, m := range notice.Messages {
		line := lineOf(m, room)
		line.New = true
		lines = append(lines, line)
	}
	slices.SortStableFunc(lines, func(a, b inbox.Line) int { return a.At.Compare(b.At) })
	markDue(lines, written)
	return lines, kept, past
}

// markDue marks what the person has said since the owner last wrote, as much as fits in a card.
func markDue(lines []inbox.Line, written []inbox.Reply) {
	var last time.Time
	for _, r := range written {
		if r.State == inbox.Sent && r.At.After(last) {
			last = r.At
		}
	}
	size := 0
	for i := len(lines) - 1; i >= 0; i-- {
		line := &lines[i]
		size += telegram.Size(line.Text) + 1
		if line.New {
			continue
		}
		if line.Mine || line.At.Before(last) || size > bodyLimit {
			return
		}
		line.Due = true
	}
}

// trim leaves the new lines, those still due and the last ones, and says whether there were more.
func trim(lines []inbox.Line, earlier bool) ([]inbox.Line, bool) {
	var left []inbox.Line
	for i, line := range lines {
		if line.New || line.Due || i >= len(lines)-cardMessages {
			left = append(left, line)
		}
	}
	return left, earlier || len(left) < len(lines)
}

func wordsOf(m wallapop.ChatMessage) string { return cmp.Or(strings.TrimSpace(m.Text), onlyInApp) }

func lineOf(m wallapop.ChatMessage, limit int) inbox.Line {
	text := wordsOf(m)
	cut := telegram.Cut(text, limit)
	return inbox.Line{Mine: m.Mine, Text: cut, At: m.At, Cut: cut != text}
}

// roomEach is how long each message can be for all of them to fit in a card.
func roomEach(messages []wallapop.ChatMessage) int {
	limit := bodyLimit
	for limit > bodyLimit/len(messages) {
		size := 0
		for _, m := range messages {
			size += min(telegram.Size(wordsOf(m)), limit) + 1
		}
		if size <= bodyLimit {
			break
		}
		limit -= limit/10 + 1
	}
	return limit
}

// talkPages splits a conversation, newest first, into what fits in one panel. A message too long for
// one is split as well.
func talkPages(messages []wallapop.ChatMessage) [][]wallapop.ChatMessage {
	pages := [][]wallapop.ChatMessage{nil}
	size := 0
	for _, m := range messages {
		parts := inParts(wordsOf(m), bodyLimit-nameLimit)
		slices.Reverse(parts)
		for _, m.Text = range parts {
			length := telegram.Size(m.Text) + 2*nameLimit/3
			last := len(pages) - 1
			if len(pages[last]) == messagesShown || (size+length > bodyLimit && len(pages[last]) > 0) {
				pages, size, last = append(pages, nil), 0, last+1
			}
			pages[last] = append(pages[last], m)
			size += length
		}
	}
	return pages
}

func inParts(text string, limit int) []string {
	var parts []string
	for telegram.Size(text) > limit {
		part := strings.TrimSuffix(telegram.Cut(text, limit), "…")
		parts, text = append(parts, part), text[len(part):]
	}
	return append(parts, text)
}

// openTalk shows the conversation of a card in the menu, which moves to the bottom.
func (b *botState) openTalk(ctx context.Context, chat string, a *account.Account, about wallapop.Conversation) (string, error) {
	talks, err := b.talks(ctx, a)
	if err != nil {
		b.log.Error("could not read a conversation", "err", err)
		return "No he podido leer la conversación, prueba otra vez", nil
	}
	talk, ok := findTalk(talks, refOf(about.ID))
	if !ok {
		return "Ya no está entre las últimas, ábrela en Wallapop", nil
	}
	_, err = b.fresh(ctx, chat, 0, b.talkPanel(a, talk, 0, time.Now()))
	return "", err
}

// pageOf splits what follows the account in a button into the conversation and the page.
func pageOf(id string) (ref string, page int) {
	ref, number, _ := strings.Cut(id, ":")
	page, _ = strconv.Atoi(number)
	return ref, page
}
