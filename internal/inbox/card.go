package inbox

import (
	"slices"
	"time"
)

// Card answers the message where a conversation goes on: what took the place of this one, or the one
// a prompt belongs to.
func (b *Book) Card(message int64) (Link, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.card(message)
}

func (p *pages) card(message int64) (Link, bool) {
	for range linksKept {
		link, ok := p.find(message)
		switch {
		case !ok:
			return Link{}, false
		case link.Moved != 0:
			message = link.Moved
		case link.Card != 0:
			message = link.Card
		default:
			return link, true
		}
	}
	return Link{}, false
}

// Replace ties a link that takes the place of an older message.
func (b *Book) Replace(old int64, link Link) error {
	link.Chat.Messages = nil
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		for i := range p.Links {
			if l := &p.Links[i]; l.Message == old {
				*l = Link{Message: old, Account: l.Account, Chat: l.Chat, Moved: link.Message}
			}
		}
		p.tie(link)
	})
}

// Latest answers the newest card of a conversation.
func (b *Book) Latest(account, chat string) (latest Link, ok bool) {
	for _, l := range b.Cards() {
		if l.Account == account && l.Chat.ID == chat && l.Message > latest.Message {
			latest, ok = l, true
		}
	}
	return latest, ok
}

// Cards answers the messages that can be written again.
func (b *Book) Cards() []Link {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(b.Links), func(l Link) bool { return l.Text == "" && l.Offer == nil })
}

// Answers are the replies written to a card, oldest first.
func (b *Book) Answers(card int64) []Reply {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Reply
	for _, r := range b.Replies {
		if r.Card == 0 {
			continue
		}
		if link, ok := b.card(r.Card); ok && link.Message == card {
			out = append(out, r)
		}
	}
	return out
}

// Mark changes where a reply is shown.
func (b *Book) Mark(message int64, change func(*Reply)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		if at := p.reply(message); at >= 0 {
			change(&p.Replies[at])
		}
	})
}

func (b *Book) OpenPrompt() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Prompt
}

func (b *Book) SetPrompt(message int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) { p.Prompt = message })
}

func (b *Book) Alert(account string) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Alerts[account]
}

// SetAlert forgets the one of the account when the message is 0.
func (b *Book) SetAlert(account string, message int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		if message == 0 {
			delete(p.Alerts, account)
			return
		}
		if p.Alerts == nil {
			p.Alerts = map[string]int64{}
		}
		p.Alerts[account] = message
	})
}

func (b *Book) Throw(messages ...int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		for _, m := range messages {
			p.Litter = append(p.Litter, Litter{Message: m, Since: time.Now()})
		}
	})
}

// TakeLitter answers the messages to delete by now and forgets them.
func (b *Book) TakeLitter(before time.Time) ([]int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []int64
	for _, l := range b.Litter {
		if !l.Since.After(before) {
			out = append(out, l.Message)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, b.note(func(p *pages) {
		p.Litter = slices.DeleteFunc(p.Litter, func(l Litter) bool { return slices.Contains(out, l.Message) })
	})
}
